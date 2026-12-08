package web

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/store"
)

// AdapterPlatformView is the OS/architecture an adapter package targets.
type AdapterPlatformView struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// AdapterInstallView is one installed adapter package. It exists even when the
// adapter process is not running. Package files and absolute paths are never
// exposed.
type AdapterInstallView struct {
	ID          string              `json:"id"`
	DisplayName string              `json:"displayName"`
	Version     string              `json:"version"`
	Autostart   bool                `json:"autostart"`
	CanStart    bool                `json:"canStart"`
	Running     bool                `json:"running"`
	PID         int                 `json:"pid,omitempty"`
	Platform    AdapterPlatformView `json:"platform"`
	InstalledAt time.Time           `json:"installedAt"`
}

// AdapterProcessStatus is the runner's process view for one installed adapter,
// independent of whether the adapter has registered through the extension
// protocol yet.
type AdapterProcessStatus struct {
	Running   bool      `json:"running"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	ExitCode  *int      `json:"exitCode,omitempty"`
}

// AdapterChannelPreview is one manifest channel shown before installation.
type AdapterChannelPreview struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// AdapterPackagePreview is the adapter.json preview shown before installation.
// UploadToken is a short-lived handle to the uploaded zip so the confirm form
// does not need to upload it again.
type AdapterPackagePreview struct {
	ID                  string                  `json:"id"`
	Version             string                  `json:"version"`
	DisplayName         string                  `json:"displayName"`
	Entry               string                  `json:"entry"`
	Args                []string                `json:"args,omitempty"`
	Autostart           bool                    `json:"autostart"`
	Platform            AdapterPlatformView     `json:"platform"`
	Channels            []AdapterChannelPreview `json:"channels,omitempty"`
	Protocol            string                  `json:"protocol"`
	ManifestProtocol    string                  `json:"manifestProtocol,omitempty"`
	PackageSize         int64                   `json:"packageSize"`
	PackageHash         string                  `json:"packageHash"`
	PrivateDependencies []string                `json:"privateDependencies,omitempty"`
	UploadToken         string                  `json:"uploadToken"`
	ExpiresAt           time.Time               `json:"expiresAt"`
}

// AdapterController is the adapter lifecycle surface the panel needs. The host
// runtime implements it; the web layer never imports the process supervisor.
type AdapterController interface {
	InstallPackage(ctx context.Context, zipPath string) (AdapterInstallView, error)
	PreviewPackage(zipPath string) (AdapterPackagePreview, error)
	Start(ctx context.Context, adapterID string) error
	Stop(ctx context.Context, adapterID string) error
	Restart(ctx context.Context, adapterID string) error
	Logs(ctx context.Context, adapterID string, tail int) (string, error)
	Status(ctx context.Context, adapterID string) (AdapterProcessStatus, error)
	SetAutostart(ctx context.Context, adapterID string, autostart bool) error
	Uninstall(ctx context.Context, adapterID, disposition string) error
	ListInstalled(ctx context.Context) ([]AdapterInstallView, error)
	RunnerConfigured() bool
}

// SetAdapterController injects adapter package installation and process
// control. Leaving it nil degrades /adapters to the live-session view.
func (s *Server) SetAdapterController(controller AdapterController) {
	if s == nil {
		return
	}
	s.adapterController = controller
}

func (s *Server) handleAdapterInstallPreview(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleInstallPreview(s, adapterInstallKind, s.adapterController, w, r, session)
}

func (s *Server) handleAdapterInstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleInstall(s, adapterInstallKind, s.adapterController, w, r, session)
}

func (s *Server) handleAdapterStart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleProcess(s, adapterInstallKind, s.adapterController, w, r, session, "start")
}

func (s *Server) handleAdapterStop(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleProcess(s, adapterInstallKind, s.adapterController, w, r, session, "stop")
}

func (s *Server) handleAdapterRestart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleProcess(s, adapterInstallKind, s.adapterController, w, r, session, "restart")
}

func (s *Server) handleAdapterLogs(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleLogs(s, adapterInstallKind, s.adapterController, w, r, session)
}

// handleAdapterUninstall removes an adapter package. A live adapter is asked to
// exit first; deleting private data requires typing the adapter id.
func (s *Server) handleAdapterUninstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	adapterID := r.PathValue("adapterId")
	disposition := strings.TrimSpace(r.FormValue("data"))
	if adapterID == "" {
		s.redirect(w, r, "", "缺少适配器 ID")
		return
	}
	switch disposition {
	case "keep", "archive", "delete":
	default:
		s.redirect(w, r, "", "请选择适配器数据的处置方式")
		return
	}
	if disposition == "delete" && strings.TrimSpace(r.FormValue("confirm")) != adapterID {
		s.redirect(w, r, "", "清除适配器数据需要输入适配器 ID 确认")
		return
	}
	if s.adapterController == nil {
		s.redirect(w, r, "", "宿主未配置适配器卸载")
		return
	}
	if err := s.adapterController.Uninstall(r.Context(), adapterID, disposition); err != nil {
		s.logger.Warn("uninstall adapter", "adapter", adapterID, "error", err)
		s.redirect(w, r, "", "卸载失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "adapter.uninstall", adapterID, disposition)
	s.redirect(w, r, "已卸载适配器（数据处置："+disposition+"）", "")
}

// loadAdapterInstalls merges installation records into live adapter cards by
// manifest id. It returns the installed packages with no process at all, and
// the ones whose runner process is up but has not registered through the
// extension protocol yet. The second set is why a just-started adapter appears
// in the online list immediately instead of after a manual refresh.
func (s *Server) loadAdapterInstalls(ctx context.Context, adapters []AdapterProcessView) ([]AdapterInstallView, []AdapterProcessView) {
	if s.adapterController == nil {
		return nil, nil
	}
	installs, err := s.adapterController.ListInstalled(ctx)
	if err != nil {
		s.logger.Warn("list installed adapters", "error", err)
		return nil, nil
	}
	online := make(map[string]int, len(adapters))
	for index := range adapters {
		online[adapters[index].ID] = index
	}
	runner := s.adapterController.RunnerConfigured()
	var offline []AdapterInstallView
	var starting []AdapterProcessView
	for _, install := range installs {
		install.CanStart = runner
		if index, live := online[install.ID]; live {
			view := &adapters[index]
			view.Installed = true
			view.Managed = true
			view.Running = true
			view.Registered = true
			view.InstalledVersion = install.Version
			view.CanStart = false
			view.Autostart = install.Autostart
			if view.Version != "" && view.Version != install.Version {
				view.InstallConflict = "安装版本 " + install.Version + " 与在线版本 " + view.Version + " 不一致"
			}
			continue
		}
		// No extension session. Ask the runner directly: a process that is
		// starting up (or failed to register) is still a live process and
		// belongs in the online list, marked as not yet registered.
		status, statusErr := s.adapterController.Status(ctx, install.ID)
		running := statusErr == nil && status.Running
		install.Running = running
		if running {
			install.PID = status.PID
			starting = append(starting, AdapterProcessView{
				ID: install.ID, DisplayName: install.DisplayName, Version: install.Version,
				Since: status.StartedAt, Running: true, Registered: false,
				ProcessPID: status.PID,
				Installed:  true, Managed: true, InstalledVersion: install.Version,
				Autostart: install.Autostart, CanStart: false,
			})
			continue
		}
		offline = append(offline, install)
	}
	return offline, starting
}

// adapterAutostart records the switch on an adapter card. Only an installed
// package carries the flag; the runtime rejects an unknown id.
func (s *Server) handleAdapterAutostart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	handleAutostart(s, adapterInstallKind, s.adapterController, w, r, session)
}
