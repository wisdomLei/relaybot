package web

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// fakePluginController records the paths the web layer hands it. The web tests
// only exercise the upload/token flow, not package extraction.
type fakePluginController struct {
	preview     PluginPackagePreview
	previewErr  error
	installErr  error
	installPath string
	installSize int64
	installs    int
	installed   []PluginInstallView
}

func (f *fakePluginController) InstallPackage(_ context.Context, zipPath string) (PluginInstallView, error) {
	f.installPath = zipPath
	f.installs++
	if info, err := os.Stat(zipPath); err == nil {
		f.installSize = info.Size()
	}
	if f.installErr != nil {
		return PluginInstallView{}, f.installErr
	}
	return PluginInstallView{ID: f.preview.ID, DisplayName: f.preview.DisplayName, Version: f.preview.Version}, nil
}

func (f *fakePluginController) PreviewPackage(string) (PluginPackagePreview, error) {
	return f.preview, f.previewErr
}

func (f *fakePluginController) Start(context.Context, string) error   { return nil }
func (f *fakePluginController) Stop(context.Context, string) error    { return nil }
func (f *fakePluginController) Restart(context.Context, string) error { return nil }
func (f *fakePluginController) Logs(context.Context, string, int) (string, error) {
	return "", nil
}
func (f *fakePluginController) Status(context.Context, string) (PluginProcessView, error) {
	return PluginProcessView{}, nil
}
func (f *fakePluginController) SetAutostart(context.Context, string, bool) error { return nil }
func (f *fakePluginController) ListInstalled(context.Context) ([]PluginInstallView, error) {
	return f.installed, nil
}
func (f *fakePluginController) RunnerConfigured() bool { return true }

func multipartPackageRequest(t *testing.T, target string, content []byte) *http.Request {
	t.Helper()
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	part, err := writer.CreateFormFile("package", "demo.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("csrf", "csrf"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, &buffer)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Referer", "/plugins")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	return request
}

func formInstallRequest(target, body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Referer", "/plugins")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	return request
}

func TestInstallPreviewReturnsTokenAndInstallConsumesIt(t *testing.T) {
	server := newTestServer(t)
	controller := &fakePluginController{preview: PluginPackagePreview{
		ID: "demo", Version: "1.0.0", DisplayName: "示例", Entry: "plugin.js",
		Permissions: []string{"message.send"}, AccessMode: "blacklist",
		DataScope: "scoped", SendScope: "scoped", PackageSize: 4, PackageHash: "hash",
		Runtime: pluginpkg.RuntimeScript, Engine: pluginpkg.EngineJS,
		Limits: &pluginpkg.Limits{TimeoutMs: 5000, MaxResponseBytes: 4096},
		RuntimePermissions: &pluginpkg.Permissions{
			Network: []string{"api.example.com"}, Storage: true,
		},
	}}
	server.SetPluginController(controller)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/plugins/install/preview", []byte("demo")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("preview status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	var preview PluginPackagePreview
	if err := json.Unmarshal(recorder.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.ID != "demo" || preview.UploadToken == "" {
		t.Fatalf("preview = %+v", preview)
	}
	if !preview.ExpiresAt.After(time.Now()) {
		t.Fatalf("token expiry = %v", preview.ExpiresAt)
	}
	if preview.Runtime != pluginpkg.RuntimeScript || preview.Engine != pluginpkg.EngineJS {
		t.Fatalf("runtime metadata = %q/%q", preview.Runtime, preview.Engine)
	}
	if preview.Limits == nil || preview.Limits.TimeoutMs != 5000 ||
		preview.Limits.MaxResponseBytes != 4096 {
		t.Fatalf("limits = %+v", preview.Limits)
	}
	if preview.RuntimePermissions == nil || !preview.RuntimePermissions.Storage ||
		len(preview.RuntimePermissions.Network) != 1 {
		t.Fatalf("runtime permissions = %+v", preview.RuntimePermissions)
	}
	path, ok := server.takeUpload(preview.UploadToken)
	if !ok {
		t.Fatal("token was not stored")
	}
	// Put it back so the install request can consume it.
	server.uploadMu.Lock()
	server.uploads[preview.UploadToken] = pendingUpload{path: path, expires: time.Now().Add(time.Minute)}
	server.uploadMu.Unlock()

	install := httptest.NewRecorder()
	server.Handler().ServeHTTP(install, formInstallRequest("/plugins/install", "csrf=csrf&uploadToken="+preview.UploadToken))
	if install.Code != http.StatusSeeOther {
		t.Fatalf("install status = %d body = %s", install.Code, install.Body.String())
	}
	if controller.installs != 1 || controller.installPath != path || controller.installSize != 4 {
		t.Fatalf("install = calls %d path %q size %d", controller.installs, controller.installPath, controller.installSize)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("uploaded temp file was not removed: %v", err)
	}

	// The token is single-use.
	reuse := httptest.NewRecorder()
	server.Handler().ServeHTTP(reuse, formInstallRequest("/plugins/install", "csrf=csrf&uploadToken="+preview.UploadToken))
	if controller.installs != 1 {
		t.Fatalf("reused token installed again: calls = %d", controller.installs)
	}
	if location := reuse.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("reused token did not report an error: %q", location)
	}
}

func TestInstallPreviewOmitsScriptMetadataForProcess(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginController(&fakePluginController{preview: PluginPackagePreview{
		ID: "demo", Version: "1.0.0", Entry: "bin/demo.exe",
		AccessMode: "blacklist", DataScope: "scoped", SendScope: "scoped",
	}})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/plugins/install/preview", []byte("demo")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("preview status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	for _, field := range []string{`"runtime"`, `"engine"`, `"limits"`, `"runtimePermissions"`} {
		if strings.Contains(recorder.Body.String(), field) {
			t.Fatalf("process preview unexpectedly contains %s: %s", field, recorder.Body.String())
		}
	}
}

func TestInstallAcceptsDirectMultipartUpload(t *testing.T) {
	server := newTestServer(t)
	controller := &fakePluginController{preview: PluginPackagePreview{ID: "demo", Version: "1.0.0"}}
	server.SetPluginController(controller)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/plugins/install", []byte("direct")))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if controller.installs != 1 || controller.installSize != 6 {
		t.Fatalf("install = calls %d size %d", controller.installs, controller.installSize)
	}
	if _, err := os.Stat(controller.installPath); !os.IsNotExist(err) {
		t.Fatalf("direct upload temp file was not removed: %v", err)
	}
}

func TestExpiredUploadTokenIsRejectedAndRemoved(t *testing.T) {
	server := newTestServer(t)
	controller := &fakePluginController{preview: PluginPackagePreview{ID: "demo", Version: "1.0.0"}}
	server.SetPluginController(controller)

	file, err := os.CreateTemp("", "relaybot-plugin-*.zip")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	file.Close()
	server.uploads = map[string]pendingUpload{
		"expired": {path: path, expires: time.Now().Add(-time.Minute)},
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, formInstallRequest("/plugins/install", "csrf=csrf&uploadToken=expired"))
	if controller.installs != 0 {
		t.Fatalf("expired token installed: calls = %d", controller.installs)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expired temp file was not removed: %v", err)
	}
}

func TestInstallPreviewWithoutController(t *testing.T) {
	server := newTestServer(t)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/plugins/install/preview", []byte("demo")))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestPluginProcessActionsUseChineseFlash(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginController(&fakePluginController{})
	for action, label := range map[string]string{"start": "启动", "stop": "停止", "restart": "重启"} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, formInstallRequest("/plugins/demo/"+action, "csrf=csrf"))
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("%s status = %d", action, recorder.Code)
		}
		location, err := url.QueryUnescape(recorder.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(location, "已请求"+label+"插件") {
			t.Fatalf("%s flash = %q", action, location)
		}
	}
}
