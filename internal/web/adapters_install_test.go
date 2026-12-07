package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeAdapterController struct {
	preview     AdapterPackagePreview
	previewErr  error
	installErr  error
	installPath string
	installSize int64
	installs    int
	actions     []string
	uninstalls  []string
	disposition string
	logs        string
	installed   []AdapterInstallView
	runner      bool
	status      map[string]AdapterProcessStatus
	autostarts  map[string]bool
}

func (f *fakeAdapterController) InstallPackage(_ context.Context, zipPath string) (AdapterInstallView, error) {
	f.installPath = zipPath
	f.installs++
	if info, err := os.Stat(zipPath); err == nil {
		f.installSize = info.Size()
	}
	if f.installErr != nil {
		return AdapterInstallView{}, f.installErr
	}
	return AdapterInstallView{ID: f.preview.ID, DisplayName: f.preview.DisplayName, Version: f.preview.Version}, nil
}

func (f *fakeAdapterController) PreviewPackage(string) (AdapterPackagePreview, error) {
	return f.preview, f.previewErr
}

func (f *fakeAdapterController) Start(context.Context, string) error {
	f.actions = append(f.actions, "start")
	return nil
}

func (f *fakeAdapterController) Stop(context.Context, string) error {
	f.actions = append(f.actions, "stop")
	return nil
}

func (f *fakeAdapterController) Restart(context.Context, string) error {
	f.actions = append(f.actions, "restart")
	return nil
}

func (f *fakeAdapterController) Logs(context.Context, string, int) (string, error) {
	return f.logs, nil
}

func (f *fakeAdapterController) Status(_ context.Context, adapterID string) (AdapterProcessStatus, error) {
	return f.status[adapterID], nil
}

func (f *fakeAdapterController) SetAutostart(_ context.Context, adapterID string, autostart bool) error {
	if f.autostarts == nil {
		f.autostarts = make(map[string]bool)
	}
	f.autostarts[adapterID] = autostart
	return nil
}

func (f *fakeAdapterController) Uninstall(_ context.Context, adapterID, disposition string) error {
	f.uninstalls = append(f.uninstalls, adapterID)
	f.disposition = disposition
	return nil
}

func (f *fakeAdapterController) ListInstalled(context.Context) ([]AdapterInstallView, error) {
	return f.installed, nil
}

func (f *fakeAdapterController) RunnerConfigured() bool { return f.runner }

func adapterPreview() AdapterPackagePreview {
	return AdapterPackagePreview{
		ID: "wechat", Version: "1.0.0", DisplayName: "微信",
		Entry: "wechat-adapter.exe", Args: []string{"--profile", "default"}, Autostart: true,
		Platform: AdapterPlatformView{OS: "windows", Arch: "amd64"},
		Channels: []AdapterChannelPreview{{ID: "wechat:default", Name: "微信"}},
		Protocol: "relaybot.pkg/v1", ManifestProtocol: "relaybot.ext/v1",
		PackageSize: 4, PackageHash: "hash",
		PrivateDependencies: []string{"private/golem-core.exe"},
	}
}

func TestAdapterInstallPreviewReturnsTokenAndInstallConsumesIt(t *testing.T) {
	server := newTestServer(t)
	controller := &fakeAdapterController{preview: adapterPreview(), runner: true}
	server.SetAdapterController(controller)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/adapters/install/preview", []byte("demo")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("preview status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	var preview AdapterPackagePreview
	if err := json.Unmarshal(recorder.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.ID != "wechat" || preview.UploadToken == "" || preview.Platform.Arch != "amd64" {
		t.Fatalf("preview = %+v", preview)
	}
	if !preview.ExpiresAt.After(time.Now()) {
		t.Fatalf("token expiry = %v", preview.ExpiresAt)
	}
	if preview.Protocol != "relaybot.pkg/v1" || preview.ManifestProtocol != "relaybot.ext/v1" ||
		len(preview.Channels) != 1 ||
		len(preview.PrivateDependencies) != 1 {
		t.Fatalf("preview contract = %+v", preview)
	}
	if strings.Contains(recorder.Body.String(), "C:\\") || strings.Contains(recorder.Body.String(), "/data/") {
		t.Fatalf("preview leaked an absolute path: %s", recorder.Body.String())
	}

	path, ok := server.takeUpload(preview.UploadToken)
	if !ok {
		t.Fatal("token was not stored")
	}
	server.uploadMu.Lock()
	server.uploads[preview.UploadToken] = pendingUpload{path: path, expires: time.Now().Add(time.Minute)}
	server.uploadMu.Unlock()

	install := httptest.NewRecorder()
	server.Handler().ServeHTTP(install, formInstallRequest("/adapters/install", "csrf=csrf&uploadToken="+preview.UploadToken))
	if install.Code != http.StatusSeeOther {
		t.Fatalf("install status = %d body = %s", install.Code, install.Body.String())
	}
	if controller.installs != 1 || controller.installPath != path || controller.installSize != 4 {
		t.Fatalf("install = calls %d path %q size %d", controller.installs, controller.installPath, controller.installSize)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("uploaded temp file was not removed: %v", err)
	}

	reuse := httptest.NewRecorder()
	server.Handler().ServeHTTP(reuse, formInstallRequest("/adapters/install", "csrf=csrf&uploadToken="+preview.UploadToken))
	if controller.installs != 1 {
		t.Fatalf("reused token installed again: calls = %d", controller.installs)
	}
	if location := reuse.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("reused token did not report an error: %q", location)
	}
}

func TestAdapterInstallAcceptsDirectMultipartUpload(t *testing.T) {
	server := newTestServer(t)
	controller := &fakeAdapterController{preview: adapterPreview()}
	server.SetAdapterController(controller)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/adapters/install", []byte("direct")))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if controller.installs != 1 || controller.installSize != 6 {
		t.Fatalf("install = calls %d size %d", controller.installs, controller.installSize)
	}
}

func TestAdapterProcessActionsAndLogs(t *testing.T) {
	server := newTestServer(t)
	controller := &fakeAdapterController{logs: "adapter line\n"}
	server.SetAdapterController(controller)

	for action, label := range map[string]string{"start": "启动", "stop": "停止", "restart": "重启"} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, formInstallRequest("/adapters/wechat/"+action, "csrf=csrf"))
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("%s status = %d", action, recorder.Code)
		}
		location, err := url.QueryUnescape(recorder.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(location, "已请求"+label+"适配器") {
			t.Fatalf("%s flash = %q", action, location)
		}
	}
	fired := make(map[string]bool, len(controller.actions))
	for _, action := range controller.actions {
		fired[action] = true
	}
	if len(controller.actions) != 3 || !fired["start"] || !fired["stop"] || !fired["restart"] {
		t.Fatalf("actions = %+v", controller.actions)
	}

	logs := httptest.NewRecorder()
	request := authenticatedRequest(t, "/adapters/wechat/logs?tail=50")
	server.Handler().ServeHTTP(logs, request)
	if logs.Code != http.StatusOK || logs.Body.String() != "adapter line\n" {
		t.Fatalf("logs = %d %q", logs.Code, logs.Body.String())
	}
}

func TestAdapterUninstallNeedsDeleteConfirmation(t *testing.T) {
	server := newTestServer(t)
	controller := &fakeAdapterController{}
	server.SetAdapterController(controller)

	missingConfirm := httptest.NewRecorder()
	server.Handler().ServeHTTP(missingConfirm, formInstallRequest("/adapters/wechat/uninstall", "csrf=csrf&data=delete"))
	if len(controller.uninstalls) != 0 {
		t.Fatal("uninstall ran without the id confirmation")
	}
	if location := missingConfirm.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("missing confirmation did not report an error: %q", location)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, formInstallRequest("/adapters/wechat/uninstall", "csrf=csrf&data=delete&confirm=wechat"))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if len(controller.uninstalls) != 1 || controller.uninstalls[0] != "wechat" || controller.disposition != "delete" {
		t.Fatalf("uninstall = %+v/%q", controller.uninstalls, controller.disposition)
	}
}

func TestAdapterWithoutControllerDegrades(t *testing.T) {
	server := newTestServer(t)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, multipartPackageRequest(t, "/adapters/install/preview", []byte("demo")))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("preview status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/adapters"))
	if page.Code != http.StatusOK {
		t.Fatalf("page status = %d", page.Code)
	}
	action := httptest.NewRecorder()
	server.Handler().ServeHTTP(action, formInstallRequest("/adapters/wechat/start", "csrf=csrf"))
	if location := action.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("action without controller did not report an error: %q", location)
	}
}

func TestLoadAdapterInstallsMergesOnlineCards(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterController(&fakeAdapterController{
		runner: true,
		installed: []AdapterInstallView{
			{ID: "wechat", Version: "1.0.0", Autostart: true},
			{ID: "offline", Version: "2.0.0", DisplayName: "Offline"},
		},
	})
	processes := []AdapterProcessView{{ID: "wechat", Version: "1.1.0"}}
	offline, starting := server.loadAdapterInstalls(context.Background(), processes)
	if len(starting) != 0 {
		t.Fatalf("no runner process is up, starting = %+v", starting)
	}
	if !processes[0].Installed || !processes[0].Managed || !processes[0].Autostart ||
		processes[0].InstalledVersion != "1.0.0" ||
		!strings.Contains(processes[0].InstallConflict, "1.0.0") {
		t.Fatalf("merged card = %+v", processes[0])
	}
	if len(offline) != 1 || offline[0].ID != "offline" || !offline[0].CanStart {
		t.Fatalf("offline installs = %+v", offline)
	}
}
