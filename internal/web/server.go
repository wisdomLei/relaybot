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
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/security"
	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/sdk/channel"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets/*.js assets/*.css
var assetFS embed.FS

const (
	sessionCookie = "relaybot_session"
	sessionTTL    = 12 * time.Hour
	loginWindow   = 15 * time.Minute
	maxAttempts   = 6
)

// panelVersion is set at release build time with
// -X github.com/wisdomLei/relaybot/internal/web.panelVersion=<version>.
var panelVersion = "0.1.0"

// AdapterPage is an adapter-owned admin page. The panel only authenticates it
// and links to it; login, QR and logout flows stay inside the adapter.
type AdapterPage struct {
	Path    string
	Title   string
	Handler http.Handler
}

type Server struct {
	cfg    config.Config
	store  *store.Store
	logger *slog.Logger
	pages  *template.Template

	channels     *channelstatus.Registry
	adapterPages []AdapterPage
	// media serves GET /media/{blobId}. It is nil until SetMediaStore is
	// called, and the route then answers 404.
	media MediaStore
	// extension is the extension protocol handler mounted at /v1. It is nil
	// until SetExtensionHandler is called.
	extension http.Handler

	startedAt     time.Time
	adapterSource func() []AdapterProcessView
	pluginSource  func() []PluginView
	// settingsPusher delivers a saved settings document to a live plugin.
	settingsPusher SettingsPusher
	// pluginUninstaller stops a plugin and removes its host rows and data
	// directory. It is nil until the runtime wires it.
	pluginUninstaller PluginUninstaller
	// pluginController installs packages and controls managed processes.
	pluginController PluginController
	// toolInvoker calls one plugin tool for the admin JSON endpoint. It is nil
	// until the runtime wires it.
	toolInvoker ToolInvoker
	// adapterController installs adapter packages and controls their managed
	// processes. It is nil when the host runs without a local runner.
	adapterController AdapterController
	// shutdown is invoked by POST /internal/shutdown after the request token
	// is verified. It is nil until the host wires the callback; the endpoint
	// answers 503 in that case.
	shutdown func()
	// ctlToken authenticates the loopback-only control API under /ctl/v1. It is
	// empty until SetCtlToken is called; the whole /ctl group then answers 404.
	ctlToken string
	// ctlLocks serializes lifecycle actions per plugin id so two concurrent
	// `relaybot ctl plugin restart` calls cannot interleave.
	ctlLocks sync.Map
	// boundAddr is the actual listener address once Serve has bound it. It is
	// used by GET /ctl/v1/ping, which reports where the host is reachable.
	boundAddr string
	// pendingUploads holds a previewed package until the administrator confirms
	// installation. Entries expire and are deleted after one install.
	uploadMu sync.Mutex
	uploads  map[string]pendingUpload

	// login forwards panel input to the adapter that owns a channel; loginFlows
	// is the in-memory login state per channel. Nothing here is persisted.
	login      LoginCommands
	loginMu    sync.Mutex
	loginFlows map[string]*loginFlow

	limitMu sync.Mutex
	limits  map[string][]time.Time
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
	}
}

func parseTemplates() (*template.Template, error) {
	return template.New("pages").Funcs(templateFuncs()).ParseFS(templateFS, "templates/*.html")
}

func New(cfg config.Config, st *store.Store, logger *slog.Logger) (*Server, error) {
	if logger == nil {
		logger = slog.Default()
	}
	pages, err := parseTemplates()
	if err != nil {
		return nil, fmt.Errorf("parse templates: %w", err)
	}
	server := &Server{
		cfg: cfg, store: st,
		logger: logger.With("component", "web"), pages: pages,
		startedAt: time.Now(),
		limits:    make(map[string][]time.Time),
	}
	if err := server.ensureSetupToken(); err != nil {
		return nil, err
	}
	return server, nil
}

// SetChannelStatus injects the adapter-reported account states. It is optional:
// the console still renders when no extension has reported a state yet.
func (s *Server) SetChannelStatus(registry *channelstatus.Registry) {
	s.channels = registry
}

// SetExtensionHandler mounts the extension protocol on the panel listener under
// /v1. Adapters and plugins then reach the host on the same address as the
// console, so a deployment only has to expose one port.
func (s *Server) SetExtensionHandler(handler http.Handler) {
	if s == nil {
		return
	}
	s.extension = handler
}

// SetShutdownCallback registers the host callback for POST /internal/shutdown.
// The endpoint is not wired into the admin session: it authenticates with the
// RELAYBOT_SHUTDOWN_TOKEN header instead.
func (s *Server) SetShutdownCallback(callback func()) {
	if s == nil {
		return
	}
	s.shutdown = callback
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
	mux.HandleFunc("GET /messages", s.auth(s.handleMessages))
	mux.HandleFunc("GET /messages/export", s.auth(s.handleMessagesExport))
	mux.HandleFunc("GET /media/{blobId}", s.auth(s.handleMedia))
	mux.HandleFunc("GET /logs", s.auth(s.handleLogsPage))
	mux.HandleFunc("GET /adapters", s.auth(s.handleAdapters))
	mux.HandleFunc("POST /channels/{channelId}/owner", s.auth(s.handleChannelOwner))
	mux.HandleFunc("POST /channels/{channelId}/mode", s.auth(s.handleChannelMode))
	mux.HandleFunc("POST /channels/{channelId}/login/start", s.auth(s.handleLoginStart))
	mux.HandleFunc("POST /channels/{channelId}/login/submit", s.auth(s.handleChannelLoginSubmit))
	mux.HandleFunc("POST /channels/{channelId}/login/cancel", s.auth(s.handleLoginCancel))
	mux.HandleFunc("GET /channels/{channelId}/login/state", s.auth(s.handleLoginState))
	mux.HandleFunc("GET /plugins", s.auth(s.handlePlugins))
	mux.HandleFunc("POST /plugins/{pluginId}/access/mode", s.auth(s.handlePluginAccessMode))
	mux.HandleFunc("POST /plugins/{pluginId}/access/data-scope", s.auth(s.handlePluginDataScope))
	mux.HandleFunc("POST /plugins/{pluginId}/access/send-scope", s.auth(s.handlePluginSendScope))
	mux.HandleFunc("POST /plugins/{pluginId}/uninstall", s.auth(s.handlePluginUninstall))
	mux.HandleFunc("POST /plugins/install", s.auth(s.handlePluginInstall))
	mux.HandleFunc("POST /plugins/install/preview", s.auth(s.handlePluginInstallPreview))
	mux.HandleFunc("POST /plugins/{pluginId}/start", s.auth(s.handlePluginStart))
	mux.HandleFunc("POST /plugins/{pluginId}/stop", s.auth(s.handlePluginStop))
	mux.HandleFunc("POST /plugins/{pluginId}/restart", s.auth(s.handlePluginRestart))
	mux.HandleFunc("POST /plugins/{pluginId}/autostart", s.auth(s.handlePluginAutostart))
	mux.HandleFunc("GET /plugins/{pluginId}/logs", s.auth(s.handlePluginLogs))
	mux.HandleFunc("GET /plugins/{pluginId}/p/{pageId}", s.auth(s.handlePluginPageOpen))
	mux.HandleFunc("POST /plugins/{pluginId}/access/scopes", s.auth(s.handlePluginAccessAdd))
	mux.HandleFunc("POST /plugins/{pluginId}/access/scopes/delete", s.auth(s.handlePluginAccessDelete))
	mux.HandleFunc("POST /plugins/capabilities/approve", s.auth(s.handlePluginCapabilitiesApprove))
	mux.HandleFunc("POST /plugins/{pluginId}/capabilities", s.auth(s.handlePluginCapabilityUpdate))
	mux.HandleFunc("POST /plugins/{pluginId}/capabilities/revoke", s.auth(s.handlePluginCapabilitiesRevoke))
	mux.HandleFunc("POST /plugins/{pluginId}/tool-grants", s.auth(s.handlePluginToolGrant))
	mux.HandleFunc("POST /plugins/{pluginId}/tool-grants/whole", s.auth(s.handlePluginToolGrantWhole))
	mux.HandleFunc("POST /api/plugins/{pluginId}/tools/{toolName}/invoke", s.auth(s.handlePluginToolInvoke))
	mux.HandleFunc("POST /plugins/{pluginId}/settings", s.auth(s.handlePluginSettingsSave))
	mux.HandleFunc("POST /plugins/{pluginId}/settings/clear", s.auth(s.handlePluginSettingsClear))
	mux.HandleFunc("GET /access", s.auth(s.handleAccess))
	mux.HandleFunc("POST /access/conversations", s.auth(s.handleAccessSave))
	mux.HandleFunc("POST /access/conversations/delete", s.auth(s.handleAccessDelete))
	mux.HandleFunc("GET /audit", s.auth(s.handleAudit))
	mux.HandleFunc("GET /data", s.auth(s.handleData))
	mux.HandleFunc("POST /data/query", s.auth(s.handleDataQuery))
	mux.HandleFunc("GET /api/logs/tail", s.auth(s.handleLogsTail))
	mux.HandleFunc("GET /api/status", s.auth(s.handleStatusAPI))
	mux.HandleFunc("GET /favicon.svg", handleFavicon)
	mux.HandleFunc("GET /favicon.ico", handleFavicon)
	mux.HandleFunc("GET /assets/theme.js", handleThemeScript)
	mux.HandleFunc("GET /assets/console.css", handleAssetStyle)
	mux.HandleFunc("GET /assets/data.js", handleAssetScript("assets/data.js"))
	mux.HandleFunc("GET /assets/logs.js", handleAssetScript("assets/logs.js"))
	mux.HandleFunc("GET /assets/status-poll.js", handleAssetScript("assets/status-poll.js"))
	mux.HandleFunc("GET /assets/media.js", handleAssetScript("assets/media.js"))
	mux.HandleFunc("GET /assets/login.js", handleAssetScript("assets/login.js"))
	mux.HandleFunc("GET /assets/capabilities.js", handleAssetScript("assets/capabilities.js"))
	mux.HandleFunc("GET /assets/plugins.js", handleAssetScript("assets/plugins.js"))
	mux.HandleFunc("GET /assets/tools.js", handleAssetScript("assets/tools.js"))
	mux.HandleFunc("GET /assets/messages.js", handleAssetScript("assets/messages.js"))
	mux.HandleFunc("GET /assets/combo.js", handleAssetScript("assets/combo.js"))
	mux.HandleFunc("GET /assets/install.js", handleAssetScript("assets/install.js"))
	mux.HandleFunc("GET /assets/settle.js", handleAssetScript("assets/settle.js"))
	mux.HandleFunc("GET /assets/adapters.js", handleAssetScript("assets/adapters.js"))
	mux.HandleFunc("GET /assets/save.js", handleAssetScript("assets/save.js"))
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
	// Adapter lifecycle routes share the /adapters/<id>/ shape with adapter-owned
	// pages mounted below. Go's ServeMux refuses two such dynamic patterns in one
	// mux, so they live in their own mux and are dispatched first. A path that
	// matches no lifecycle route falls through to the page mux unchanged.
	adapterMux := http.NewServeMux()
	adapterMux.Handle("POST /adapters/install/preview", s.auth(s.handleAdapterInstallPreview))
	adapterMux.Handle("POST /adapters/install", s.auth(s.handleAdapterInstall))
	adapterMux.Handle("POST /adapters/{adapterId}/start", s.auth(s.handleAdapterStart))
	adapterMux.Handle("POST /adapters/{adapterId}/stop", s.auth(s.handleAdapterStop))
	adapterMux.Handle("POST /adapters/{adapterId}/restart", s.auth(s.handleAdapterRestart))
	adapterMux.Handle("POST /adapters/{adapterId}/autostart", s.auth(s.handleAdapterAutostart))
	adapterMux.Handle("GET /adapters/{adapterId}/logs", s.auth(s.handleAdapterLogs))
	adapterMux.Handle("POST /adapters/{adapterId}/uninstall", s.auth(s.handleAdapterUninstall))

	// The local control API lives on its own mux so it never shares a pattern
	// with the panel's catch-all routes and never touches the cookie session.
	ctlMux := s.ctlRoutes()

	// The internal shutdown path is dispatched before the mux so a disabled
	// endpoint is indistinguishable from a missing one (404 for every method),
	// and so it can coexist with the catch-all "GET /" route.
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/internal/shutdown" {
			s.handleInternalShutdown(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/ctl/") {
			// With no token the whole group is indistinguishable from a missing
			// path, exactly like the shutdown endpoint above.
			if s.ctlToken == "" {
				http.NotFound(w, r)
				return
			}
			s.ctlGate(ctlMux).ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/adapters/") {
			// Handler reports the match; ServeHTTP performs the dispatch that
			// populates PathValue for the lifecycle handlers.
			if _, pattern := adapterMux.Handler(r); pattern != "" {
				adapterMux.ServeHTTP(w, r)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
	root := s.headers(base)
	if s.extension == nil {
		return root
	}
	// The extension protocol owns every /v1/ request before the console mux
	// sees it. Dispatching here rather than registering "/v1/" on the same
	// mux avoids a Go 1.22 ServeMux conflict with the catch-all "GET /" page
	// route, and keeps extension traffic out of the console's cookie checks.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1" || strings.HasPrefix(r.URL.Path, "/v1/") {
			s.extension.ServeHTTP(w, r)
			return
		}
		root.ServeHTTP(w, r)
	})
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
			// panelVersion is a release constant, not a content hash, so a long
			// max-age would keep serving stale scripts after an upgrade.
			w.Header().Set("Cache-Control", "no-cache")
			_, _ = w.Write(data)
			return
		}
		http.Error(w, "script unavailable", http.StatusInternalServerError)
	}
}

// handleAssetStyle serves the console stylesheet. It is public because the
// login and setup pages load it before a session exists, and it carries the
// colour tokens the theme script reads.
func handleAssetStyle(w http.ResponseWriter, _ *http.Request) {
	data, err := assetFS.ReadFile("assets/console.css")
	if err != nil {
		http.Error(w, "stylesheet unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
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
	w.Header().Set("Cache-Control", "no-cache")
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

// Run binds the configured panel address and serves until ctx is cancelled.
// Callers that need the actual bound address (for example to publish it in
// runtime.json) should bind with config.Config.Listen and call Serve.
func (s *Server) Run(ctx context.Context) error {
	listener, err := s.cfg.Listen()
	if err != nil {
		return err
	}
	return s.Serve(ctx, listener)
}

// Serve serves the panel on an already-bound listener until ctx is cancelled.
// The caller owns the listener and must close it if Serve is not reached.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	if listener != nil {
		// Read by /ctl/v1/ping. Serve builds the handler after this write, so
		// requests cannot observe the field change.
		s.boundAddr = listener.Addr().String()
	}
	server := &http.Server{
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
	s.logger.Info("admin panel listening", "addr", listener.Addr().String())
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// handleInternalShutdown lets a local supervisor stop the host. It is reachable
// only from loopback and requires a token from RELAYBOT_SHUTDOWN_TOKEN. When
// that variable is empty the route does not exist at all (404).
func (s *Server) handleInternalShutdown(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(os.Getenv("RELAYBOT_SHUTDOWN_TOKEN"))
	if token == "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	ip := net.ParseIP(remoteIP(r))
	if ip == nil || !ip.IsLoopback() {
		http.Error(w, "shutdown is only available on loopback", http.StatusForbidden)
		return
	}
	if !security.EqualToken(token, strings.TrimSpace(r.Header.Get("X-RelayBot-Shutdown-Token"))) {
		http.Error(w, "invalid shutdown token", http.StatusForbidden)
		return
	}
	if s.shutdown == nil {
		http.Error(w, "shutdown is not configured", http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusAccepted)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	s.shutdown()
}

func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	problems := make([]string, 0, 4)
	if err := s.store.Ping(ctx); err != nil {
		problems = append(problems, "database")
	}
	payload := map[string]any{
		"ok": len(problems) == 0, "problems": problems,
	}
	if s.channels != nil {
		payload["channels"] = s.channels.Snapshot()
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
	Title   string
	Actor   string
	CSRF    string
	Message string
	Error   string
	// SetupToken is filled only by the first-run setup page so the browser can
	// prefill the token input. It is never logged.
	SetupToken       string
	Nav              string
	Refresh          int
	Host             HostView
	ChannelsOnline   int
	ChannelsTotal    int
	ChannelRows      []channelRowView
	AdapterPages     []adapterPageView
	AdapterProcesses []AdapterProcessView
	// AdapterInstalls are installed adapter packages with no live session.
	AdapterInstalls        []AdapterInstallView
	AdapterRunnerAvailable bool
	// AdapterInstallPreview is reserved for the adapter install form. The
	// preview endpoint returns JSON; the page can render this field after a
	// future navigation.
	AdapterInstallPreview *AdapterPackagePreview
	// LoginFlows maps a channel id to its in-memory login state. It is only
	// filled for channels that reported login methods.
	LoginFlows    map[string]LoginView
	Plugins       []PluginView
	PluginsOnline int
	// PluginInstalls are installed packages with no live session. They are
	// shown separately from online plugin cards.
	PluginInstalls        []PluginInstallView
	PluginRunnerAvailable bool
	// PendingCapabilityGroups drives the authorization dialog the layout
	// renders on every page.
	PendingCapabilityGroups []CapabilityGroupView
	AccessChannels          []accessChannelRow
	AccessOverrides         []accessOverrideRow
	AccessConvs             []messageOption
	AuditEvents             []domain.AuditEvent
	AuditActor              string
	AuditAction             string
	AuditQuery              string
	Messages                []domain.Message
	// MessageMedia holds the blob attachments of the message at the same index
	// as Messages, so a row can render its download links without re-parsing
	// SegmentsJSON in the template.
	MessageMedia [][]mediaView
	Filter       domain.MessageFilter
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
	ChannelOptions      []messageOption
	Version             string
	Query               string
	DataSchema          []store.SchemaTable
	DataSQL             string
	DataResult          *store.QueryResult
	DataError           string
	// DataPresets are the read-only shortcut queries rendered as buttons.
	DataPresets []dataPreset
	// LogSources/LogSource drive the unified log window's tabs and its initial
	// selection (?source=).
	LogSources []logSource
	LogSource  string
}

func (s *Server) baseData(r *http.Request, session store.AdminSession, title string) pageData {
	// The layout renders the log sheet on every authenticated page, so every
	// page needs the tab list. An unknown ?source= falls back to the host tab.
	sources := s.logSources(r.Context())
	requested := strings.TrimSpace(r.URL.Query().Get("source"))
	if !logSourceKnown(sources, requested) {
		requested = "host"
	}
	return pageData{
		Title: title, Actor: session.Actor, CSRF: session.CSRF, Nav: navKey(r.URL.Path),
		Message: r.URL.Query().Get("msg"), Error: r.URL.Query().Get("err"),
		Version: panelVersion, AdapterPages: s.adapterPageViews(),
		PendingCapabilityGroups: s.pendingCapabilityGroups(r.Context(), s.pluginViews()),
		LogSources:              sources,
		LogSource:               requested,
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
		target = "/"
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
