package web

// Shared install and process-control handlers for adapter and plugin packages.
//
// Both kinds expose the same panel contract: the same form fields, redirects,
// flash wording shape, status codes and audit event shape. What actually differs
// is a short list of nouns (audit/log key and user-facing Chinese name), the
// route path variable, the typed preview/install values and their ID/version
// accessors. installKind carries those, so the handlers below can be written
// once while every message, log key and audit action stays identical to what
// the per-kind handlers emitted before.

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
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/store"
)

// packageLifecycle is the kind-agnostic slice of the adapter and plugin
// controllers the panel drives. Both concrete controllers satisfy it, so the
// handlers take this interface rather than duplicating a typed copy per kind.
// Status/ListInstalled/Uninstall stay on the per-kind interfaces: they feed the
// page merge and uninstall flows that are still kind-specific.
type packageLifecycle[P any, I any] interface {
	InstallPackage(ctx context.Context, zipPath string) (I, error)
	PreviewPackage(zipPath string) (P, error)
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string) error
	Restart(ctx context.Context, id string) error
	Logs(ctx context.Context, id string, tail int) (string, error)
	SetAutostart(ctx context.Context, id string, autostart bool) error
}

// installKind describes one package kind for the shared handlers. noun is the
// english audit/log key ("adapter" or "plugin"); label is the user-facing
// Chinese noun. The accessors keep the shared code free of type switches.
type installKind[P any, I any] struct {
	noun        string
	label       string
	idPathValue string

	previewID      func(P) string
	previewVersion func(P) string
	installID      func(I) string
	installVersion func(I) string
	// attachUpload returns the preview with the upload token and expiry set.
	// It takes and returns a value so previews keep their struct (not pointer)
	// JSON shape.
	attachUpload func(P, string, time.Time) P
}

var adapterInstallKind = installKind[AdapterPackagePreview, AdapterInstallView]{
	noun:           "adapter",
	label:          "适配器",
	idPathValue:    "adapterId",
	previewID:      func(preview AdapterPackagePreview) string { return preview.ID },
	previewVersion: func(preview AdapterPackagePreview) string { return preview.Version },
	installID:      func(item AdapterInstallView) string { return item.ID },
	installVersion: func(item AdapterInstallView) string { return item.Version },
	attachUpload: func(preview AdapterPackagePreview, token string, expires time.Time) AdapterPackagePreview {
		preview.UploadToken = token
		preview.ExpiresAt = expires
		return preview
	},
}

var pluginInstallKind = installKind[PluginPackagePreview, PluginInstallView]{
	noun:           "plugin",
	label:          "插件",
	idPathValue:    "pluginId",
	previewID:      func(preview PluginPackagePreview) string { return preview.ID },
	previewVersion: func(preview PluginPackagePreview) string { return preview.Version },
	installID:      func(item PluginInstallView) string { return item.ID },
	installVersion: func(item PluginInstallView) string { return item.Version },
	attachUpload: func(preview PluginPackagePreview, token string, expires time.Time) PluginPackagePreview {
		preview.UploadToken = token
		preview.ExpiresAt = expires
		return preview
	},
}

// handleInstallPreview reads the manifest and hashes the package without
// extracting it. The zip is kept under a short-lived token.
func handleInstallPreview[P any, I any](s *Server, kind installKind[P, I],
	controller packageLifecycle[P, I], w http.ResponseWriter, r *http.Request,
	session store.AdminSession) {
	if controller == nil {
		writeJSONStatus(w, http.StatusServiceUnavailable, map[string]string{"error": kind.label + "安装未配置"})
		return
	}
	path, err := s.saveUploadedPackage(r)
	if err != nil {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "读取" + kind.label + "包失败"})
		return
	}
	preview, err := controller.PreviewPackage(path)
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
	preview = kind.attachUpload(preview, token, expiresAt)
	_ = s.store.AddAudit(r.Context(), session.Actor, kind.noun+".install.preview",
		kind.previewID(preview), kind.previewVersion(preview))
	writeJSONStatus(w, http.StatusOK, preview)
}

// handleInstall accepts one package, either uploaded directly or referenced by
// the UploadToken a preview returned. Extraction and recording happen
// synchronously; the process is not started.
func handleInstall[P any, I any](s *Server, kind installKind[P, I],
	controller packageLifecycle[P, I], w http.ResponseWriter, r *http.Request,
	session store.AdminSession) {
	if controller == nil {
		s.redirect(w, r, "", "宿主未配置"+kind.label+"安装")
		return
	}
	zipPath, cleanup, err := s.packageForInstall(r)
	if err != nil {
		s.logger.Warn("read "+kind.noun+" package", "error", err)
		s.redirect(w, r, "", "读取"+kind.label+"包失败："+s.publicError(err))
		return
	}
	defer cleanup()
	item, err := controller.InstallPackage(r.Context(), zipPath)
	if err != nil {
		s.logger.Warn("install "+kind.noun+" package", "error", err)
		s.redirect(w, r, "", "安装失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, kind.noun+".install",
		kind.installID(item), kind.installVersion(item))
	s.redirect(w, r, fmt.Sprintf("已安装 %s %s，请在%s卡片中启动",
		kind.installID(item), kind.installVersion(item), kind.label), "")
}

// handleProcess runs one start/stop/restart action. The controller method and
// audit action are selected by action, so the per-kind wrappers differ only in
// the kind they pass.
func handleProcess[P any, I any](s *Server, kind installKind[P, I],
	controller packageLifecycle[P, I], w http.ResponseWriter, r *http.Request,
	session store.AdminSession, action string) {
	id := r.PathValue(kind.idPathValue)
	if controller == nil {
		s.redirect(w, r, "", "宿主未配置"+kind.label+"进程控制")
		return
	}
	if id == "" {
		s.redirect(w, r, "", "缺少"+kind.label+" ID")
		return
	}
	var err error
	switch action {
	case "start":
		err = controller.Start(r.Context(), id)
	case "stop":
		err = controller.Stop(r.Context(), id)
	case "restart":
		err = controller.Restart(r.Context(), id)
	}
	if err != nil {
		s.logger.Warn(kind.noun+" process action", kind.noun, id, "action", action, "error", err)
		s.redirect(w, r, "", "操作失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, kind.noun+"."+action, id, "")
	label := map[string]string{"start": "启动", "stop": "停止", "restart": "重启"}[action]
	s.redirect(w, r, "已请求"+label+kind.label, "")
}

// handleLogs returns the runner log as plain text.
func handleLogs[P any, I any](s *Server, kind installKind[P, I],
	controller packageLifecycle[P, I], w http.ResponseWriter, r *http.Request,
	_ store.AdminSession) {
	id := r.PathValue(kind.idPathValue)
	if controller == nil {
		http.Error(w, kind.label+"进程控制未配置", http.StatusServiceUnavailable)
		return
	}
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	text, err := controller.Logs(r.Context(), id, tail)
	if err != nil {
		http.Error(w, s.publicError(err), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// handleAutostart records the switch on an installed package card. Only an
// installed package carries the flag; the runtime rejects an unknown id.
func handleAutostart[P any, I any](s *Server, kind installKind[P, I],
	controller packageLifecycle[P, I], w http.ResponseWriter, r *http.Request,
	session store.AdminSession) {
	id := r.PathValue(kind.idPathValue)
	if controller == nil {
		s.redirect(w, r, "", "宿主未配置"+kind.label+"进程控制")
		return
	}
	if id == "" {
		s.redirect(w, r, "", "缺少"+kind.label+" ID")
		return
	}
	autostart := parseSwitchValue(r.FormValue("autostart"))
	if err := controller.SetAutostart(r.Context(), id, autostart); err != nil {
		s.logger.Warn("set "+kind.noun+" autostart", kind.noun, id, "error", err)
		s.redirect(w, r, "", "保存开机自启失败："+s.publicError(err))
		return
	}
	label := "已关闭开机自启"
	if autostart {
		label = "已开启开机自启"
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, kind.noun+".autostart", id, formatSwitchValue(autostart))
	s.redirect(w, r, label, "")
}

// --- shared upload/plumbing helpers (same behaviour for both kinds) ---

type pendingUpload struct {
	path    string
	expires time.Time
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
	temp, err := os.CreateTemp("", "relaybotplugin-*.zip")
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
