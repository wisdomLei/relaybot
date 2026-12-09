package web

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/store"
)

// PluginInstallView is one installed package. It exists even when the plugin
// process is not running.
type PluginInstallView struct {
	ID          string    `json:"id"`
	DisplayName string    `json:"displayName"`
	Version     string    `json:"version"`
	Runtime     string    `json:"runtime,omitempty"`
	Engine      string    `json:"engine,omitempty"`
	Autostart   bool      `json:"autostart"`
	CanStart    bool      `json:"canStart"`
	Running     bool      `json:"running"`
	PID         int       `json:"pid,omitempty"`
	InstalledAt time.Time `json:"installedAt"`
	// Pages are the last stored page table. An offline install shows them
	// greyed out, never as clickable links.
	Pages []PluginPageView `json:"pages,omitempty"`

	// Entry, ExecutableHash and PackageHash are not part of the panel's JSON
	// contract. They back the local control API (web/ctl.go), which builds its
	// own object; json:"-" keeps every existing panel response unchanged.
	Entry          string `json:"-"`
	ExecutableHash string `json:"-"`
	PackageHash    string `json:"-"`
}

// PluginProcessView is the runner's minimal process status.
type PluginProcessView struct {
	Running   bool      `json:"running"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	ExitCode  *int      `json:"exitCode,omitempty"`
	ExitedAt  time.Time `json:"exitedAt,omitempty"`
}

// PluginToolPreview is one tool in an install preview.
type PluginToolPreview struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// PluginPackagePreview is the manifest preview shown before installation.
// UploadToken is a short-lived handle to the uploaded zip, so the confirm form
// does not need to upload it again.
type PluginPackagePreview struct {
	ID             string              `json:"id"`
	Version        string              `json:"version"`
	DisplayName    string              `json:"displayName"`
	Entry          string              `json:"entry"`
	Permissions    []string            `json:"permissions,omitempty"`
	Events         []string            `json:"events,omitempty"`
	Tools          []PluginToolPreview `json:"tools,omitempty"`
	SettingsSchema json.RawMessage     `json:"settingsSchema,omitempty"`
	AccessMode     string              `json:"accessMode"`
	DataScope      string              `json:"dataScope"`
	SendScope      string              `json:"sendScope"`
	PackageSize    int64               `json:"packageSize"`
	PackageHash    string              `json:"packageHash"`
	UploadToken    string              `json:"uploadToken"`
	ExpiresAt      time.Time           `json:"expiresAt"`

	// Script runtime metadata. Omitted for process plugins so older clients see
	// the same response shape and treat the package as the default runtime.
	Runtime            string                 `json:"runtime,omitempty"`
	Engine             string                 `json:"engine,omitempty"`
	Limits             *pluginpkg.Limits      `json:"limits,omitempty"`
	RuntimePermissions *pluginpkg.Permissions `json:"runtimePermissions,omitempty"`
}

// PluginController is the lifecycle surface the panel needs. The host runtime
// implements it through a small adapter; the web layer does not import the
// process supervisor.
type PluginController interface {
	InstallPackage(ctx context.Context, zipPath string) (PluginInstallView, error)
	PreviewPackage(zipPath string) (PluginPackagePreview, error)
	Start(ctx context.Context, pluginID string) error
	Stop(ctx context.Context, pluginID string) error
	Restart(ctx context.Context, pluginID string) error
	Logs(ctx context.Context, pluginID string, tail int) (string, error)
	Status(ctx context.Context, pluginID string) (PluginProcessView, error)
	SetAutostart(ctx context.Context, pluginID string, autostart bool) error
	ListInstalled(ctx context.Context) ([]PluginInstallView, error)
	RunnerConfigured() bool
}

// SetPluginController injects package installation and process control.
func (s *Server) SetPluginController(controller PluginController) {
	if s == nil {
		return
	}
	s.pluginController = controller
}

func (s *Server) handlePluginInstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleInstall(s, pluginInstallKind, s.pluginController, w, r, session)
}

func (s *Server) handlePluginInstallPreview(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleInstallPreview(s, pluginInstallKind, s.pluginController, w, r, session)
}

func (s *Server) handlePluginStart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleProcess(s, pluginInstallKind, s.pluginController, w, r, session, "start")
}

func (s *Server) handlePluginStop(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleProcess(s, pluginInstallKind, s.pluginController, w, r, session, "stop")
}

func (s *Server) handlePluginRestart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleProcess(s, pluginInstallKind, s.pluginController, w, r, session, "restart")
}

func (s *Server) handlePluginLogs(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleLogs(s, pluginInstallKind, s.pluginController, w, r, session)
}

// loadPluginInstalls merges installation records into the online plugin cards
// and returns the records with no live process plus the ones whose runner
// process is up but has not registered yet. The second set makes a just-started
// plugin show up immediately.
func (s *Server) loadPluginInstalls(ctx context.Context, plugins []PluginView) ([]PluginInstallView, []PluginView) {
	if s.pluginController == nil {
		return nil, nil
	}
	installs, err := s.pluginController.ListInstalled(ctx)
	if err != nil {
		s.logger.Warn("list installed plugins", "error", err)
		return nil, nil
	}
	online := make(map[string]int, len(plugins))
	for index := range plugins {
		online[plugins[index].ID] = index
	}
	runner := s.pluginController.RunnerConfigured()
	var offline []PluginInstallView
	var starting []PluginView
	for _, install := range installs {
		install.CanStart = runner
		if index, live := online[install.ID]; live {
			view := &plugins[index]
			view.Installed = true
			view.Managed = true
			view.Running = true
			view.Registered = true
			view.InstalledVersion = install.Version
			view.CanStart = false
			view.Autostart = install.Autostart
			view.Runtime = install.Runtime
			view.Engine = install.Engine
			if view.Version != "" && view.Version != install.Version {
				view.InstallConflict = "安装版本 " + install.Version + " 与在线版本 " + view.Version + " 不一致"
			}
			continue
		}
		status, statusErr := s.pluginController.Status(ctx, install.ID)
		running := statusErr == nil && status.Running
		install.Running = running
		if running {
			install.PID = status.PID
			starting = append(starting, PluginView{
				ID: install.ID, DisplayName: install.DisplayName, Version: install.Version,
				Since: status.StartedAt, Running: true, Registered: false,
				ProcessPID: status.PID,
				Installed:  true, Managed: true, InstalledVersion: install.Version,
				Autostart: install.Autostart, CanStart: false,
				Runtime: install.Runtime, Engine: install.Engine,
			})
			continue
		}
		offline = append(offline, install)
	}
	return offline, starting
}

// handlePluginAutostart records the switch on a plugin card.
func (s *Server) handlePluginAutostart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleAutostart(s, pluginInstallKind, s.pluginController, w, r, session)
}
