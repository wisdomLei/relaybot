package web

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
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

// handleAdapterInstallPreview reads adapter.json and hashes the package without
// extracting it. The zip is kept under a short-lived token.
func (s *Server) handleAdapterInstallPreview(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	if s.adapterController == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "适配器安装未配置"})
		return
	}
	path, err := s.saveUploadedPackage(r)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "读取适配器包失败"})
		return
	}
	preview, err := s.adapterController.PreviewPackage(path)
	if err != nil {
		_ = os.Remove(path)
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": s.publicError(err)})
		return
	}
	token, expiresAt, err := s.rememberUpload(path)
	if err != nil {
		_ = os.Remove(path)
		writeJSONStatus(w, http.StatusInternalServerError, map[string]string{"error": "保存上传失败"})
		return
	}
	preview.UploadToken = token
	preview.ExpiresAt = expiresAt
	_ = s.store.AddAudit(r.Context(), session.Actor, "adapter.install.preview", preview.ID, preview.Version)
	writeJSONStatus(w, http.StatusOK, preview)
}

// handleAdapterInstall accepts one adapter package, either uploaded directly or
// referenced by the UploadToken a preview returned. Extraction and recording
// happen synchronously; the process is not started.
func (s *Server) handleAdapterInstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	if s.adapterController == nil {
		s.redirect(w, r, "", "宿主未配置适配器安装")
		return
	}
	zipPath, cleanup, err := s.packageForInstall(r)
	if err != nil {
		s.logger.Warn("read adapter package", "error", err)
		s.redirect(w, r, "", "读取适配器包失败："+s.publicError(err))
		return
	}
	defer cleanup()
	item, err := s.adapterController.InstallPackage(r.Context(), zipPath)
	if err != nil {
		s.logger.Warn("install adapter package", "error", err)
		s.redirect(w, r, "", "安装失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "adapter.install", item.ID, item.Version)
	s.redirect(w, r, fmt.Sprintf("已安装 %s %s，请在适配器卡片中启动", item.ID, item.Version), "")
}

func (s *Server) handleAdapterStart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handleAdapterProcess(w, r, session, "start")
}

func (s *Server) handleAdapterStop(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handleAdapterProcess(w, r, session, "stop")
}

func (s *Server) handleAdapterRestart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handleAdapterProcess(w, r, session, "restart")
}

func (s *Server) handleAdapterProcess(w http.ResponseWriter, r *http.Request, session store.AdminSession, action string) {
	adapterID := r.PathValue("adapterId")
	if s.adapterController == nil {
		s.redirect(w, r, "", "宿主未配置适配器进程控制")
		return
	}
	if adapterID == "" {
		s.redirect(w, r, "", "缺少适配器 ID")
		return
	}
	var err error
	switch action {
	case "start":
		err = s.adapterController.Start(r.Context(), adapterID)
	case "stop":
		err = s.adapterController.Stop(r.Context(), adapterID)
	case "restart":
		err = s.adapterController.Restart(r.Context(), adapterID)
	}
	if err != nil {
		s.logger.Warn("adapter process action", "adapter", adapterID, "action", action, "error", err)
		s.redirect(w, r, "", "操作失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "adapter."+action, adapterID, "")
	label := map[string]string{"start": "启动", "stop": "停止", "restart": "重启"}[action]
	s.redirect(w, r, "已请求"+label+"适配器", "")
}

// handleAdapterLogs returns the runner log as plain text.
func (s *Server) handleAdapterLogs(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	adapterID := r.PathValue("adapterId")
	if s.adapterController == nil {
		http.Error(w, "适配器进程控制未配置", http.StatusServiceUnavailable)
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	text, err := s.adapterController.Logs(r.Context(), adapterID, tail)
	if err != nil {
		http.Error(w, s.publicError(err), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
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
	adapterID := r.PathValue("adapterId")
	if s.adapterController == nil {
		s.redirect(w, r, "", "宿主未配置适配器进程控制")
		return
	}
	if adapterID == "" {
		s.redirect(w, r, "", "缺少适配器 ID")
		return
	}
	autostart := parseSwitchValue(r.FormValue("autostart"))
	if err := s.adapterController.SetAutostart(r.Context(), adapterID, autostart); err != nil {
		s.logger.Warn("set adapter autostart", "adapter", adapterID, "error", err)
		s.redirect(w, r, "", "保存开机自启失败："+s.publicError(err))
		return
	}
	label := "已关闭开机自启"
	if autostart {
		label = "已开启开机自启"
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "adapter.autostart", adapterID, formatSwitchValue(autostart))
	s.redirect(w, r, label, "")
}

// parseSwitchValue reads the hidden field of a switch form. The value is the
// state to store, so an unknown or missing value means "off" only when the form
// explicitly asked for it; anything unparseable is treated as off, matching the
// unchecked switch the browser submitted.
func parseSwitchValue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

func formatSwitchValue(value bool) string {
	if value {
		return "1"
	}
	return "0"
}
