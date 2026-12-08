package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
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
}

// PluginProcessView is the runner's minimal process status.
type PluginProcessView struct {
	Running   bool      `json:"running"`
	PID       int       `json:"pid,omitempty"`
	StartedAt time.Time `json:"startedAt,omitempty"`
	ExitCode  *int      `json:"exitCode,omitempty"`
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

type pendingUpload struct {
	path    string
	expires time.Time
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

// handlePluginInstall accepts one zip package, either uploaded directly or
// referenced by the UploadToken a preview returned. Extraction and recording
// happen synchronously; the process is not started.
func (s *Server) handlePluginInstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	if s.pluginController == nil {
		s.redirect(w, r, "", "宿主未配置插件安装")
		return
	}
	zipPath, cleanup, err := s.packageForInstall(r)
	if err != nil {
		s.logger.Warn("read plugin package", "error", err)
		s.redirect(w, r, "", "读取插件包失败："+s.publicError(err))
		return
	}
	defer cleanup()
	item, err := s.pluginController.InstallPackage(r.Context(), zipPath)
	if err != nil {
		s.logger.Warn("install plugin package", "error", err)
		s.redirect(w, r, "", "安装失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.install", item.ID, item.Version)
	s.redirect(w, r, fmt.Sprintf("已安装 %s %s，请在插件卡片中启动", item.ID, item.Version), "")
}

// handlePluginInstallPreview reads plugin.json and hashes the package without
// extracting it. The zip is kept under a short-lived token so the confirm form
// can install it without a second upload.
func (s *Server) handlePluginInstallPreview(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	if s.pluginController == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": "插件安装未配置"})
		return
	}
	path, err := s.saveUploadedPackage(r)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "读取插件包失败"})
		return
	}
	preview, err := s.pluginController.PreviewPackage(path)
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
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.install.preview", preview.ID, preview.Version)
	writeJSONStatus(w, http.StatusOK, preview)
}

func writeJSONStatus(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) packageForInstall(r *http.Request) (string, func(), error) {
	if token := r.FormValue("uploadToken"); token != "" {
		path, ok := s.takeUpload(token)
		if !ok {
			return "", func() {}, fmt.Errorf("预览已过期，请重新上传")
		}
		return path, func() { _ = os.Remove(path) }, nil
	}
	path, err := s.saveUploadedPackage(r)
	if err != nil {
		return "", func() {}, err
	}
	return path, func() { _ = os.Remove(path) }, nil
}

// saveUploadedPackage copies the multipart part to a temp file and returns the
// path. The caller owns the file.
func (s *Server) saveUploadedPackage(r *http.Request) (string, error) {
	file, _, err := r.FormFile("package")
	if err != nil {
		return "", err
	}
	defer file.Close()
	temp, err := os.CreateTemp("", "relaybot-plugin-*.zip")
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(temp, io.LimitReader(file, 256<<20)); err != nil {
		temp.Close()
		_ = os.Remove(temp.Name())
		return "", err
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(temp.Name())
		return "", err
	}
	return temp.Name(), nil
}

func (s *Server) rememberUpload(path string) (string, time.Time, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := hex.EncodeToString(raw)
	expires := time.Now().Add(15 * time.Minute)
	s.uploadMu.Lock()
	if s.uploads == nil {
		s.uploads = make(map[string]pendingUpload)
	}
	s.pruneUploadsLocked(time.Now())
	// Bound disk use: each preview keeps up to one package on disk until it is
	// installed or expires. Drop the entry that expires first when full.
	const maxPendingUploads = 8
	for len(s.uploads) >= maxPendingUploads {
		oldestToken, oldest := "", time.Time{}
		for candidate, entry := range s.uploads {
			if oldestToken == "" || entry.expires.Before(oldest) {
				oldestToken, oldest = candidate, entry.expires
			}
		}
		_ = os.Remove(s.uploads[oldestToken].path)
		delete(s.uploads, oldestToken)
	}
	s.uploads[token] = pendingUpload{path: path, expires: expires}
	s.uploadMu.Unlock()
	return token, expires, nil
}

func (s *Server) takeUpload(token string) (string, bool) {
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	entry, ok := s.uploads[token]
	if !ok {
		return "", false
	}
	delete(s.uploads, token)
	if time.Now().After(entry.expires) {
		_ = os.Remove(entry.path)
		return "", false
	}
	return entry.path, true
}

func (s *Server) pruneUploadsLocked(now time.Time) {
	for token, entry := range s.uploads {
		if now.After(entry.expires) {
			_ = os.Remove(entry.path)
			delete(s.uploads, token)
		}
	}
}

func (s *Server) handlePluginStart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handlePluginProcess(w, r, session, "start")
}

func (s *Server) handlePluginStop(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handlePluginProcess(w, r, session, "stop")
}

func (s *Server) handlePluginRestart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handlePluginProcess(w, r, session, "restart")
}

func (s *Server) handlePluginProcess(w http.ResponseWriter, r *http.Request, session store.AdminSession, action string) {
	pluginID := r.PathValue("pluginId")
	if s.pluginController == nil {
		s.redirect(w, r, "", "宿主未配置插件进程控制")
		return
	}
	if pluginID == "" {
		s.redirect(w, r, "", "缺少插件 ID")
		return
	}
	var err error
	switch action {
	case "start":
		err = s.pluginController.Start(r.Context(), pluginID)
	case "stop":
		err = s.pluginController.Stop(r.Context(), pluginID)
	case "restart":
		err = s.pluginController.Restart(r.Context(), pluginID)
	}
	if err != nil {
		s.logger.Warn("plugin process action", "plugin", pluginID, "action", action, "error", err)
		s.redirect(w, r, "", "操作失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin."+action, pluginID, "")
	label := map[string]string{"start": "启动", "stop": "停止", "restart": "重启"}[action]
	s.redirect(w, r, "已请求"+label+"插件", "")
}

// handlePluginLogs returns the runner log as plain text. The page can fetch it
// and place it in a read-only <pre>.
func (s *Server) handlePluginLogs(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	if s.pluginController == nil {
		http.Error(w, "插件进程控制未配置", http.StatusServiceUnavailable)
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	text, err := s.pluginController.Logs(r.Context(), pluginID, tail)
	if err != nil {
		http.Error(w, s.publicError(err), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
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
	pluginID := r.PathValue("pluginId")
	if s.pluginController == nil {
		s.redirect(w, r, "", "宿主未配置插件进程控制")
		return
	}
	if pluginID == "" {
		s.redirect(w, r, "", "缺少插件 ID")
		return
	}
	autostart := parseSwitchValue(r.FormValue("autostart"))
	if err := s.pluginController.SetAutostart(r.Context(), pluginID, autostart); err != nil {
		s.logger.Warn("set plugin autostart", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "保存开机自启失败："+s.publicError(err))
		return
	}
	label := "已关闭开机自启"
	if autostart {
		label = "已开启开机自启"
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.autostart", pluginID, formatSwitchValue(autostart))
	s.redirect(w, r, label, "")
}
