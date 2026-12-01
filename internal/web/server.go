// Package web serves the embedded Chinese admin panel. Authentication uses an
// HttpOnly session cookie with a per-session CSRF token; all state-changing
// requests are checked against the cookie and the request Origin.
package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"relaybot/channel"
	"relaybot/internal/channelstatus"
	"relaybot/internal/config"
	"relaybot/internal/directory"
	"relaybot/internal/domain"
	"relaybot/internal/perm"
	"relaybot/internal/pluginabi"
	"relaybot/internal/pluginhost"
	"relaybot/internal/store"
	"relaybot/internal/toolregistry"
)

//go:embed templates/*.html
var templateFS embed.FS

const (
	sessionCookie = "relaybot_session"
	sessionTTL    = 12 * time.Hour
	loginWindow   = 15 * time.Minute
	maxAttempts   = 6
)

// adminCaller is the narrow plugin-console surface used by the web panel. It
// is an interface so console handlers can be tested with a fake plugin.
type adminCaller interface {
	CallAdmin(context.Context, string, pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error)
}

// devSessions is the optional development-bridge surface used by the panel.
// The concrete implementation lives in the plugin runtime adapter.
type devSessions interface {
	Snapshot() []pluginabi.DevSession
}

// AdapterPage is an adapter-owned admin page. The panel only authenticates it
// and links to it; login, QR and logout flows stay inside the adapter.
type AdapterPage struct {
	Path    string
	Title   string
	Handler http.Handler
}

type Server struct {
	cfg     config.Config
	store   *store.Store
	plugins *pluginhost.Supervisor
	admin   adminCaller
	logger  *slog.Logger
	pages   *template.Template

	devSessions  devSessions
	devToken     string
	devAddr      string
	devAllowlist []string

	names        nameRefresher
	dir          directory.Resolver
	channels     *channelstatus.Registry
	tools        *toolregistry.Registry
	adapterPages []AdapterPage

	limitMu sync.Mutex
	limits  map[string][]time.Time

	assetMu  sync.Mutex
	assetKey []byte
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"timefmt": func(value time.Time) string {
			if value.IsZero() {
				return ""
			}
			return value.Local().Format("2006-01-02 15:04:05")
		},
		"truncate": func(value string, limit int) string {
			runes := []rune(value)
			if len(runes) <= limit {
				return value
			}
			return string(runes[:limit]) + "…"
		},
		"logtime": func(value string) string {
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
				if parsed, err := time.Parse(layout, value); err == nil {
					return parsed.Local().Format("01-02 15:04:05")
				}
			}
			return value
		},
		"join":    func(values []string) string { return strings.Join(values, ",") },
		"tagline": func(values []string) string { return strings.Join(values, " ") },
		"consolehref": func(pluginID, scope, status, tag string, page int) string {
			return consoleURL(pluginID, scope, status, tag, page)
		},
	}
}

func parseTemplates() (*template.Template, error) {
	return template.New("pages").Funcs(templateFuncs()).ParseFS(templateFS, "templates/*.html")
}

func New(cfg config.Config, st *store.Store, supervisor *pluginhost.Supervisor, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	pages, err := parseTemplates()
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	server := &Server{
		cfg: cfg, store: st, plugins: supervisor,
		logger: logger.With("component", "web"), pages: pages,
		limits: make(map[string][]time.Time),
	}
	if supervisor != nil {
		server.admin = supervisor
	}
	if err := server.ensureSetupToken(); err != nil {
		return nil, err
	}
	return server, nil
}

// SetDevBridge injects the optional development bridge. It is nil-safe so the
// panel works when RELAYBOT_DEV_BRIDGE is disabled.
func (s *Server) SetDevBridge(registry devSessions, token, addr string, allowlist []string) {
	s.devSessions = registry
	s.devToken = token
	s.devAddr = addr
	s.devAllowlist = append([]string(nil), allowlist...)
}

// SetNameResolver injects the optional background name resolver. It is
// nil-safe: the console works without it, only the refresh button is hidden.
func (s *Server) SetNameResolver(resolver nameRefresher) {
	s.names = resolver
}

// SetDirectory injects the channel-neutral group resolver. It is optional: the
// permission page still lists cached groups, and only its ID validation falls
// back to accepting non-empty IDs.
func (s *Server) SetDirectory(resolver directory.Resolver) {
	s.dir = resolver
}

// SetChannelStatus injects the adapter-reported account states. It is optional:
// the console still renders when no extension has reported a state yet.
func (s *Server) SetChannelStatus(registry *channelstatus.Registry) {
	s.channels = registry
}

// SetToolRegistry exposes the MCP tool plugins in the status payload. It is
// optional; hosts without tool plugins pass nil or an empty registry.
func (s *Server) SetToolRegistry(registry *toolregistry.Registry) {
	s.tools = registry
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupSubmit)
	mux.HandleFunc("GET /login", s.handleLoginPage)
	mux.HandleFunc("POST /login", s.handleLoginSubmit)
	mux.HandleFunc("POST /logout", s.auth(s.handleLogout))
	mux.HandleFunc("GET /", s.auth(s.handleDashboard))
	mux.HandleFunc("GET /plugins", s.auth(s.handlePlugins))
	mux.HandleFunc("POST /plugins/{id}/enable", s.auth(s.handlePluginEnable))
	mux.HandleFunc("POST /plugins/{id}/disable", s.auth(s.handlePluginDisable))
	mux.HandleFunc("POST /plugins/{id}/global", s.auth(s.handlePluginGlobal))
	mux.HandleFunc("POST /plugins/reorder", s.auth(s.handlePluginReorder))
	mux.HandleFunc("POST /plugins/{id}/reload", s.auth(s.handlePluginReload))
	mux.HandleFunc("POST /plugins/upload", s.authUpload(s.handlePluginUploadNew))
	mux.HandleFunc("POST /plugins/{id}/upload", s.authUpload(s.handlePluginUploadExisting))
	mux.HandleFunc("POST /plugins/{id}/reset", s.auth(s.handlePluginReset))
	mux.HandleFunc("POST /plugins/{id}/uninstall", s.auth(s.handlePluginUninstall))
	mux.HandleFunc("POST /plugins/{id}/settings", s.auth(s.handlePluginSettings))
	mux.HandleFunc("POST /plugins/{id}/keywords", s.auth(s.handlePluginKeywords))
	mux.HandleFunc("POST /plugins/{id}/acl", s.auth(s.handlePluginACL))
	mux.HandleFunc("GET /plugins/{id}/console", s.auth(s.handlePluginConsole))
	mux.HandleFunc("GET /plugins/{id}/console/ui", s.auth(s.handlePluginConsoleUI))
	mux.HandleFunc("POST /plugins/{id}/console/rpc", s.authJSON(s.handlePluginConsoleRPC))
	mux.HandleFunc("GET /plugins/{id}/console/asset", s.authAsset(s.handlePluginConsoleAsset))
	mux.HandleFunc("POST /plugins/{id}/console/decision", s.auth(s.handlePluginConsoleDecision))
	mux.HandleFunc("POST /plugins/{id}/console/batch", s.auth(s.handlePluginConsoleBatch))
	mux.HandleFunc("POST /plugins/{id}/console/tags", s.auth(s.handlePluginConsoleTags))
	mux.HandleFunc("GET /assets/console-bridge.js", s.auth(s.handleConsoleBridgeScript))
	mux.HandleFunc("GET /messages", s.auth(s.handleMessages))
	mux.HandleFunc("GET /messages/export", s.auth(s.handleMessagesExport))
	mux.HandleFunc("GET /data", s.auth(s.handleData))
	mux.HandleFunc("POST /data/query", s.auth(s.handleDataQuery))
	mux.HandleFunc("GET /settings", s.auth(s.handleSettings))
	mux.HandleFunc("POST /settings", s.auth(s.handleSettingsSave))
	mux.HandleFunc("GET /permissions", s.auth(s.handlePermissions))
	mux.HandleFunc("POST /permissions/policy", s.auth(s.handlePermissionPolicy))
	mux.HandleFunc("POST /permissions/role", s.auth(s.handlePermissionRole))
	mux.HandleFunc("POST /permissions/plugin-admin", s.auth(s.handlePermissionPluginAdmin))
	mux.HandleFunc("POST /permissions/exception", s.auth(s.handlePermissionException))
	mux.HandleFunc("POST /permissions/no-mention", s.auth(s.handlePermissionNoMention))
	mux.HandleFunc("POST /permissions/names", s.auth(s.handlePermissionNames))
	mux.HandleFunc("GET /api/logs/tail", s.auth(s.handleLogsTail))
	mux.HandleFunc("GET /devbridge", s.auth(s.handleDevBridge))
	mux.HandleFunc("GET /api/devbridge/status", s.auth(s.handleDevBridgeStatus))
	mux.HandleFunc("GET /api/status", s.auth(s.handleStatusAPI))
	mux.HandleFunc("GET /favicon.svg", handleFavicon)
	mux.HandleFunc("GET /favicon.ico", handleFavicon)
	mux.HandleFunc("GET /assets/theme.js", handleThemeScript)
	mux.HandleFunc("GET /assets/permissions.js", handlePermissionsScript)
	mux.HandleFunc("GET /assets/console.js", handleAssetScript("assets/console.js"))
	mux.HandleFunc("GET /assets/plugins.js", handleAssetScript("assets/plugins.js"))
	mux.HandleFunc("GET /assets/data.js", handleAssetScript("assets/data.js"))
	for _, page := range s.adapterPages {
		page := page
		prefix := page.Path + "/"
		mux.Handle("GET "+page.Path, s.auth(func(w http.ResponseWriter, r *http.Request, _ store.AdminSession) {
			http.Redirect(w, r, prefix, http.StatusSeeOther)
		}))
		mux.Handle("GET "+prefix, s.auth(func(w http.ResponseWriter, r *http.Request, _ store.AdminSession) {
			http.StripPrefix(page.Path, page.Handler).ServeHTTP(w, r)
		}))
	}
	return s.headers(mux)
}

// handleAssetScript serves a small static script from the embedded assets. The
// scripts contain no data; the pages still require a session.
func handleAssetScript(names ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		for _, name := range names {
			data, err := assetFS.ReadFile(name)
			if err != nil {
				continue
			}
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			w.Header().Set("Cache-Control", "private, max-age=86400")
			_, _ = w.Write(data)
			return
		}
		http.Error(w, "script unavailable", http.StatusInternalServerError)
	}
}

// handleThemeScript serves the light/dark switch. It is public because the
// login and setup pages need it before a session exists.
func handleThemeScript(w http.ResponseWriter, _ *http.Request) {
	data, err := assetFS.ReadFile("assets/theme.js")
	if err != nil {
		http.Error(w, "script unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(data)
}

// handlePermissionsScript serves the auto-submit behaviour of the plugin
// selector on the permission page. It is public and contains no data.
func handlePermissionsScript(w http.ResponseWriter, _ *http.Request) {
	data, err := assetFS.ReadFile("assets/permissions.js")
	if err != nil {
		http.Error(w, "script unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(data)
}

// faviconSVG is served under both names: modern browsers use the link tag,
// while Edge still probes /favicon.ico on its own.
const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` +
	`<rect width="64" height="64" rx="14" fill="#2563eb"/>` +
	`<path d="M14 20l7 24 11-17 11 17 7-24" fill="none" stroke="#fff"` +
	` stroke-width="6" stroke-linecap="round" stroke-linejoin="round"/></svg>`

func handleFavicon(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.WriteString(w, faviconSVG)
}

// Run serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	server := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	s.logger.Info("admin panel listening", "addr", s.cfg.ListenAddr)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	problems := make([]string, 0, 4)
	if err := s.store.Ping(ctx); err != nil {
		problems = append(problems, "database")
	}
	enabled, _ := s.store.ListEnabledPlugins(ctx)
	running := 0
	for _, plugin := range enabled {
		if plugin.Status == "running" {
			running++
		}
	}
	payload := map[string]any{
		"ok": len(problems) == 0, "problems": problems,
		"plugins_enabled": len(enabled), "plugins_running": running,
	}
	if s.channels != nil {
		payload["channels"] = s.channels.Snapshot()
	}
	if s.tools != nil {
		payload["tools"] = s.tools.Snapshot()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	code := http.StatusOK
	if len(problems) > 0 {
		code = http.StatusServiceUnavailable
	}
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(payload)
}

type pageData struct {
	Title          string
	Actor          string
	CSRF           string
	Message        string
	Error          string
	Nav            string
	Refresh        int
	Channels       []channelStatusView
	ChannelsOnline int
	AdapterPages   []adapterPageView
	Stats          domain.Stats
	Plugins        []pluginView
	PluginCount    int
	Messages       []domain.Message
	Filter         domain.MessageFilter
	// MessageFrom/To are the date-input values; Filter.To is stored as the
	// exclusive end of the day, so it must be rendered one day earlier.
	MessageFrom     string
	MessageTo       string
	MessageFiltered bool
	MessageTotal    int
	MessagePage     int
	MessagePages    int
	MessagePrevURL  string
	MessageNextURL  string
	// MessageOptions feed the searchable conversation and sender pickers.
	ConversationOptions []messageOption
	SenderOptions       []messageOption
	Settings            settingsView
	Permissions         permissionsView
	Audit               []domain.AuditEvent
	Errors              []domain.ErrorEvent
	HasAdmin            bool
	Version             string
	Query               string
	DataSchema          []store.SchemaTable
	DataSQL             string
	DataResult          *store.QueryResult
	DataError           string

	DevEnabled   bool
	DevAddr      string
	DevToken     string
	DevAllowlist string
	DevSessions  []devSessionView

	Console consoleView
}

func (s *Server) baseData(r *http.Request, session store.AdminSession, title string) pageData {
	return pageData{
		Title: title, Actor: session.Actor, CSRF: session.CSRF, Nav: navKey(r.URL.Path),
		Message: r.URL.Query().Get("msg"), Error: r.URL.Query().Get("err"),
		Version: "1.3.4", AdapterPages: s.adapterPageViews(),
	}
}

// MountAdapterPage attaches an adapter-owned admin page under an authenticated
// path. The platform never renders the adapter's login or account screens; it
// only links to them.
func (s *Server) MountAdapterPage(path, title string, handler http.Handler) {
	path = strings.TrimRight(strings.TrimSpace(path), "/")
	if s == nil || handler == nil || path == "" || !strings.HasPrefix(path, "/") {
		return
	}
	for index := range s.adapterPages {
		if s.adapterPages[index].Path == path {
			s.adapterPages[index] = AdapterPage{Path: path, Title: title, Handler: handler}
			return
		}
	}
	s.adapterPages = append(s.adapterPages, AdapterPage{Path: path, Title: title, Handler: handler})
}

type adapterPageView struct {
	Path  string
	Title string
}

func (s *Server) adapterPageViews() []adapterPageView {
	if s == nil || len(s.adapterPages) == 0 {
		return nil
	}
	views := make([]adapterPageView, 0, len(s.adapterPages))
	for _, page := range s.adapterPages {
		views = append(views, adapterPageView{Path: page.Path, Title: page.Title})
	}
	return views
}

type channelStatusView struct {
	ID         string
	Account    string
	State      string
	StateLabel string
	Reason     string
	Since      time.Time
}

func (s *Server) channelViews() ([]channelStatusView, int) {
	if s == nil || s.channels == nil {
		return nil, 0
	}
	statuses := s.channels.Snapshot()
	views := make([]channelStatusView, 0, len(statuses))
	online := 0
	for _, status := range statuses {
		account := strings.TrimSpace(status.Account.Name)
		if account == "" {
			account = strings.TrimSpace(status.Account.ID)
		}
		if status.State == channel.AccountOnline {
			online++
		}
		views = append(views, channelStatusView{
			ID: string(status.ChannelID), Account: account,
			State: string(status.State), StateLabel: channelStateLabel(status.State),
			Reason: status.Reason, Since: status.Since,
		})
	}
	return views, online
}

func channelStateLabel(state channel.AccountState) string {
	switch state {
	case channel.AccountOnline:
		return "在线"
	case channel.AccountOffline:
		return "离线"
	case channel.AccountLoggedOut:
		return "未登录"
	case channel.AccountExpired:
		return "登录失效"
	case "":
		return "未知"
	default:
		return string(state)
	}
}

func nonEmptyText(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func (s *Server) render(w http.ResponseWriter, name string, data pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.pages.ExecuteTemplate(w, name, data); err != nil {
		s.logger.Error("render template", "template", name, "error", err)
	}
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, message, problem string) {
	target := r.Referer()
	if target == "" {
		target = "/plugins"
	}
	if parsed, err := url.Parse(target); err == nil {
		query := parsed.Query()
		if message != "" {
			query.Set("msg", message)
		}
		if problem != "" {
			query.Set("err", problem)
		}
		parsed.RawQuery = query.Encode()
		target = parsed.String()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) setting(ctx context.Context, key string) string {
	value, _, _ := s.store.GetSetting(ctx, key)
	return value
}

// describeIDs turns a comma-separated wxid setting into a readable list with
// resolved names, so the settings page confirms who holds each role.
func (s *Server) describeIDs(ctx context.Context, raw string) string {
	set := perm.ParseIDs(raw)
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if name := s.subjectName(ctx, "", id); name != "" && name != id {
			parts = append(parts, name+"（"+id+"）")
			continue
		}
		parts = append(parts, id)
	}
	return strings.Join(parts, "、")
}

func (s *Server) publicError(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}
