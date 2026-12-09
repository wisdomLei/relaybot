// The /ctl/v1 API is the loopback-only control surface `relaybot ctl` uses to
// drive plugin lifecycle from a terminal. It is intentionally separate from the
// admin panel: requests authenticate with a bearer token from
// `<data>/secrets/ctl.token`, are accepted only from loopback, and reject any
// browser Origin. Every successful action is written to the same audit table
// the panel uses, with actor "ctl:local".
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/security"
)

const (
	// ctlAPIVersion is the wire version reported by GET /ctl/v1/ping. The CLI
	// refuses to talk to a host that answers with anything else.
	ctlAPIVersion = "1"
	// ctlClientHeader carries the invoking CLI's pid for the audit row. It is a
	// hint only: it must look like "pid=<digits>" to be used.
	ctlClientHeader = "X-RelayBot-Ctl-Client"
	// ctlDefaultLogTail and ctlMaxLogTail bound GET .../logs?tail=N.
	ctlDefaultLogTail = 200
	ctlMaxLogTail     = 2000
)

// ctlPluginIDPattern mirrors the manifest id rule, so a malformed path value
// never reaches the installation store or the runner.
var ctlPluginIDPattern = regexp.MustCompile(protocol.PluginIDPattern)

type ctlErrorEnvelope struct {
	Error ctlErrorBody `json:"error"`
}

type ctlErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ctlPingResponse struct {
	Version      string    `json:"version"`
	PID          int       `json:"pid"`
	Listen       string    `json:"listen"`
	StartedAt    time.Time `json:"startedAt"`
	PanelVersion string    `json:"panelVersion"`
}

type ctlPluginList struct {
	RunnerConfigured bool              `json:"runnerConfigured"`
	Plugins          []ctlPluginStatus `json:"plugins"`
}

// ctlPluginStatus is one installed plugin merged with the runner's process
// status. statusError explains why the process status is unavailable; a single
// failing plugin never fails the whole list.
type ctlPluginStatus struct {
	PluginID       string    `json:"pluginId"`
	DisplayName    string    `json:"displayName"`
	Version        string    `json:"version"`
	Runtime        string    `json:"runtime"`
	Autostart      bool      `json:"autostart"`
	InstalledAt    time.Time `json:"installedAt"`
	Entry          string    `json:"entry"`
	ExecutableHash string    `json:"executableHash"`
	PackageHash    string    `json:"packageHash"`
	Registered     bool      `json:"registered"`
	Running        bool      `json:"running"`
	PID            int       `json:"pid"`
	StartedAt      time.Time `json:"startedAt"`
	ExitCode       *int      `json:"exitCode"`
	ExitedAt       time.Time `json:"exitedAt"`
	StatusError    string    `json:"statusError,omitempty"`
}

type ctlLogsResponse struct {
	PluginID string `json:"pluginId"`
	Tail     int    `json:"tail"`
	Log      string `json:"log"`
}

// SetCtlToken enables the /ctl/v1 group and installs its bearer token. An empty
// token leaves the group disabled (404 for every path), which is what the host
// does when the token file could not be generated.
func (s *Server) SetCtlToken(token string) {
	if s == nil {
		return
	}
	s.ctlToken = strings.TrimSpace(token)
}

// ctlRoutes builds the control API mux. Method mismatches stay with
// http.ServeMux so they get a 405 and an Allow header; unknown paths are 404.
func (s *Server) ctlRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ctl/v1/ping", s.handleCtlPing)
	mux.HandleFunc("GET /ctl/v1/plugins", s.handleCtlList)
	mux.HandleFunc("GET /ctl/v1/plugins/{pluginId}", s.handleCtlStatus)
	mux.HandleFunc("GET /ctl/v1/plugins/{pluginId}/logs", s.handleCtlLogs)
	mux.HandleFunc("POST /ctl/v1/plugins/{pluginId}/start", s.handleCtlStart)
	mux.HandleFunc("POST /ctl/v1/plugins/{pluginId}/stop", s.handleCtlStop)
	mux.HandleFunc("POST /ctl/v1/plugins/{pluginId}/restart", s.handleCtlRestart)
	return mux
}

// ctlGate enforces loopback, no-Origin and bearer-token rules before the mux
// sees the request. It never consults X-Forwarded-For or X-Real-IP: those are
// attacker-controlled once a reverse proxy is in front.
func (s *Server) ctlGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := net.ParseIP(remoteIP(r))
		if ip == nil || !ip.IsLoopback() {
			s.writeCtlError(w, http.StatusForbidden, "forbidden", "control API is only available on loopback")
			return
		}
		if r.Header.Get("Origin") != "" {
			s.writeCtlError(w, http.StatusForbidden, "forbidden", "browser origins are not allowed")
			return
		}
		token := ctlBearerToken(r.Header.Get("Authorization"))
		if token == "" || !security.EqualToken(token, s.ctlToken) {
			s.writeCtlError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid control token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleCtlPing(w http.ResponseWriter, _ *http.Request) {
	listen := s.boundAddr
	if listen == "" {
		listen = s.cfg.ListenAddr
	}
	writeCtlJSON(w, http.StatusOK, ctlPingResponse{
		Version:      ctlAPIVersion,
		PID:          os.Getpid(),
		Listen:       listen,
		StartedAt:    s.startedAt,
		PanelVersion: panelVersion,
	})
}

func (s *Server) handleCtlList(w http.ResponseWriter, r *http.Request) {
	installs, err := s.ctlInstalls(r.Context())
	if err != nil {
		s.writeCtlError(w, http.StatusInternalServerError, "internal", s.publicError(err))
		return
	}
	runner := s.ctlRunnerConfigured()
	plugins := make([]ctlPluginStatus, 0, len(installs))
	for _, install := range installs {
		plugins = append(plugins, s.ctlPluginObject(r.Context(), install, runner))
	}
	writeCtlJSON(w, http.StatusOK, ctlPluginList{RunnerConfigured: runner, Plugins: plugins})
}

func (s *Server) handleCtlStatus(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ctlPluginID(w, r)
	if !ok {
		return
	}
	install, found, err := s.ctlFindInstall(r.Context(), id)
	if err != nil {
		s.writeCtlError(w, http.StatusInternalServerError, "internal", s.publicError(err))
		return
	}
	if !found {
		s.writeCtlError(w, http.StatusNotFound, "not_found", fmt.Sprintf("plugin %q is not installed", id))
		return
	}
	writeCtlJSON(w, http.StatusOK, s.ctlPluginObject(r.Context(), install, s.ctlRunnerConfigured()))
}

func (s *Server) handleCtlStart(w http.ResponseWriter, r *http.Request) {
	s.handleCtlAction(w, r, "start")
}

func (s *Server) handleCtlStop(w http.ResponseWriter, r *http.Request) {
	s.handleCtlAction(w, r, "stop")
}

func (s *Server) handleCtlRestart(w http.ResponseWriter, r *http.Request) {
	s.handleCtlAction(w, r, "restart")
}

// handleCtlAction runs one idempotent lifecycle action. Actions on the same
// plugin id serialize; different ids run in parallel.
func (s *Server) handleCtlAction(w http.ResponseWriter, r *http.Request, action string) {
	id, ok := s.ctlPluginID(w, r)
	if !ok {
		return
	}
	install, found, err := s.ctlFindInstall(r.Context(), id)
	if err != nil {
		s.writeCtlError(w, http.StatusInternalServerError, "internal", s.publicError(err))
		return
	}
	if !found {
		s.writeCtlError(w, http.StatusNotFound, "not_found", fmt.Sprintf("plugin %q is not installed", id))
		return
	}
	if !s.ctlRunnerConfigured() {
		s.writeCtlError(w, http.StatusConflict, "runner_unavailable", "runner is not configured")
		return
	}

	lock := s.ctlLock(id)
	lock.Lock()
	defer lock.Unlock()

	// The status query makes the action idempotent: start on a running plugin
	// and stop on a stopped one do not reach the runner at all.
	current, statusErr := s.pluginController.Status(r.Context(), id)
	var actionErr error
	switch action {
	case "start":
		if statusErr != nil || !current.Running {
			actionErr = s.pluginController.Start(r.Context(), id)
		}
	case "stop":
		if statusErr != nil || current.Running {
			actionErr = s.pluginController.Stop(r.Context(), id)
		}
	case "restart":
		if statusErr == nil && !current.Running {
			// Nothing is running, so restart is start.
			actionErr = s.pluginController.Start(r.Context(), id)
		} else {
			actionErr = s.pluginController.Restart(r.Context(), id)
		}
	}
	if actionErr != nil {
		s.writeCtlActionError(w, actionErr)
		return
	}
	_ = s.store.AddAudit(r.Context(), "ctl:local", "plugin."+action, id,
		"loopback pid="+ctlClientPID(r))
	writeCtlJSON(w, http.StatusOK, s.ctlPluginObject(r.Context(), install, true))
}

func (s *Server) handleCtlLogs(w http.ResponseWriter, r *http.Request) {
	id, ok := s.ctlPluginID(w, r)
	if !ok {
		return
	}
	tail := ctlDefaultLogTail
	if raw := strings.TrimSpace(r.URL.Query().Get("tail")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			s.writeCtlError(w, http.StatusBadRequest, "bad_request", "tail must be an integer")
			return
		}
		tail = value
	}
	if tail < 1 {
		tail = 1
	}
	if tail > ctlMaxLogTail {
		tail = ctlMaxLogTail
	}

	if _, found, err := s.ctlFindInstall(r.Context(), id); err != nil {
		s.writeCtlError(w, http.StatusInternalServerError, "internal", s.publicError(err))
		return
	} else if !found {
		s.writeCtlError(w, http.StatusNotFound, "not_found", fmt.Sprintf("plugin %q is not installed", id))
		return
	}
	if !s.ctlRunnerConfigured() {
		s.writeCtlError(w, http.StatusConflict, "runner_unavailable", "runner is not configured")
		return
	}
	text, err := s.pluginController.Logs(r.Context(), id, tail)
	if err != nil {
		s.writeCtlActionError(w, err)
		return
	}
	writeCtlJSON(w, http.StatusOK, ctlLogsResponse{PluginID: id, Tail: tail, Log: text})
}

// ctlPluginObject merges an installation record with the runner status.
func (s *Server) ctlPluginObject(ctx context.Context, install PluginInstallView, runner bool) ctlPluginStatus {
	object := ctlPluginStatus{
		PluginID:       install.ID,
		DisplayName:    install.DisplayName,
		Version:        install.Version,
		Runtime:        install.Runtime,
		Autostart:      install.Autostart,
		InstalledAt:    install.InstalledAt,
		Entry:          install.Entry,
		ExecutableHash: install.ExecutableHash,
		PackageHash:    install.PackageHash,
		Registered:     s.pluginOnline(install.ID),
	}
	if !runner {
		object.StatusError = "runner is not configured"
		return object
	}
	status, err := s.pluginController.Status(ctx, install.ID)
	if err != nil {
		object.StatusError = s.publicError(err)
		return object
	}
	object.Running = status.Running
	object.PID = status.PID
	object.StartedAt = status.StartedAt
	object.ExitCode = status.ExitCode
	object.ExitedAt = status.ExitedAt
	return object
}

func (s *Server) ctlInstalls(ctx context.Context) ([]PluginInstallView, error) {
	if s.pluginController == nil {
		return nil, nil
	}
	return s.pluginController.ListInstalled(ctx)
}

func (s *Server) ctlRunnerConfigured() bool {
	return s.pluginController != nil && s.pluginController.RunnerConfigured()
}

func (s *Server) ctlFindInstall(ctx context.Context, id string) (PluginInstallView, bool, error) {
	installs, err := s.ctlInstalls(ctx)
	if err != nil {
		return PluginInstallView{}, false, err
	}
	for _, install := range installs {
		if install.ID == id {
			return install, true, nil
		}
	}
	return PluginInstallView{}, false, nil
}

// ctlPluginID validates the path value before any store or runner call.
func (s *Server) ctlPluginID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("pluginId")
	if !ctlPluginIDPattern.MatchString(id) {
		s.writeCtlError(w, http.StatusBadRequest, "bad_request", "invalid plugin id")
		return "", false
	}
	return id, true
}

func (s *Server) ctlLock(id string) *sync.Mutex {
	if value, ok := s.ctlLocks.Load(id); ok {
		return value.(*sync.Mutex)
	}
	value, _ := s.ctlLocks.LoadOrStore(id, &sync.Mutex{})
	return value.(*sync.Mutex)
}

func (s *Server) writeCtlActionError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, channel.ErrNotFound):
		s.writeCtlError(w, http.StatusNotFound, "not_found", s.publicError(err))
	case errors.Is(err, channel.ErrUnavailable):
		s.writeCtlError(w, http.StatusConflict, "runner_unavailable", s.publicError(err))
	default:
		s.writeCtlError(w, http.StatusBadGateway, "internal", s.publicError(err))
	}
}

func (s *Server) writeCtlError(w http.ResponseWriter, status int, code, message string) {
	writeCtlJSON(w, status, ctlErrorEnvelope{Error: ctlErrorBody{Code: code, Message: message}})
}

func writeCtlJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func ctlBearerToken(header string) string {
	const prefix = "Bearer "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(header[len(prefix):])
}

// ctlClientPID accepts only a "pid=<1..10 digits>" hint from the CLI. Anything
// else is recorded as unknown; the header is never trusted for decisions.
func ctlClientPID(r *http.Request) string {
	const prefix = "pid="
	value := strings.TrimSpace(r.Header.Get(ctlClientHeader))
	if !strings.HasPrefix(value, prefix) {
		return "unknown"
	}
	digits := strings.TrimPrefix(value, prefix)
	if len(digits) < 1 || len(digits) > 10 {
		return "unknown"
	}
	for _, char := range digits {
		if char < '0' || char > '9' {
			return "unknown"
		}
	}
	return digits
}
