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

// panelRecord captures what the shared handlers hand to the controller. The
// generic recorder below is wrapped by one typed shell per kind so it can be
// installed as an AdapterController or PluginController.
type panelRecord struct {
	installs    int
	installPath string
	actions     []string
	autostarts  map[string]bool
	logs        string
}

type panelController[P any, I any] struct {
	record  *panelRecord
	preview P
	install I
}

func (c *panelController[P, I]) InstallPackage(_ context.Context, zipPath string) (I, error) {
	c.record.installs++
	c.record.installPath = zipPath
	return c.install, nil
}

func (c *panelController[P, I]) PreviewPackage(string) (P, error) { return c.preview, nil }

func (c *panelController[P, I]) Start(context.Context, string) error {
	c.record.actions = append(c.record.actions, "start")
	return nil
}

func (c *panelController[P, I]) Stop(context.Context, string) error {
	c.record.actions = append(c.record.actions, "stop")
	return nil
}

func (c *panelController[P, I]) Restart(context.Context, string) error {
	c.record.actions = append(c.record.actions, "restart")
	return nil
}

func (c *panelController[P, I]) Logs(context.Context, string, int) (string, error) {
	return c.record.logs, nil
}

func (c *panelController[P, I]) SetAutostart(_ context.Context, id string, autostart bool) error {
	if c.record.autostarts == nil {
		c.record.autostarts = make(map[string]bool)
	}
	c.record.autostarts[id] = autostart
	return nil
}

type adapterPanelController struct {
	*panelController[AdapterPackagePreview, AdapterInstallView]
}

func (c *adapterPanelController) Status(context.Context, string) (AdapterProcessStatus, error) {
	return AdapterProcessStatus{}, nil
}

func (c *adapterPanelController) Uninstall(context.Context, string, string) error { return nil }

func (c *adapterPanelController) ListInstalled(context.Context) ([]AdapterInstallView, error) {
	return nil, nil
}

func (c *adapterPanelController) RunnerConfigured() bool { return true }

type pluginPanelController struct {
	*panelController[PluginPackagePreview, PluginInstallView]
}

func (c *pluginPanelController) Status(context.Context, string) (PluginProcessView, error) {
	return PluginProcessView{}, nil
}

func (c *pluginPanelController) ListInstalled(context.Context) ([]PluginInstallView, error) {
	return nil, nil
}

func (c *pluginPanelController) RunnerConfigured() bool { return true }

type panelKindCase struct {
	name    string
	base    string
	label   string
	audit   string
	install func(*Server) *panelRecord
}

func panelKindCases() []panelKindCase {
	return []panelKindCase{
		{
			name:  "adapter",
			base:  "/adapters",
			label: "适配器",
			audit: "adapter",
			install: func(server *Server) *panelRecord {
				record := &panelRecord{logs: "adapter line\n"}
				server.SetAdapterController(&adapterPanelController{
					panelController: &panelController[AdapterPackagePreview, AdapterInstallView]{
						record: record,
						preview: AdapterPackagePreview{
							ID: "demo", Version: "1.0.0", DisplayName: "示例",
							Platform: AdapterPlatformView{OS: "windows", Arch: "amd64"},
						},
						install: AdapterInstallView{ID: "demo", Version: "1.0.0"},
					},
				})
				return record
			},
		},
		{
			name:  "plugin",
			base:  "/plugins",
			label: "插件",
			audit: "plugin",
			install: func(server *Server) *panelRecord {
				record := &panelRecord{logs: "plugin line\n"}
				server.SetPluginController(&pluginPanelController{
					panelController: &panelController[PluginPackagePreview, PluginInstallView]{
						record: record,
						preview: PluginPackagePreview{
							ID: "demo", Version: "1.0.0", DisplayName: "示例",
							AccessMode: "blacklist", DataScope: "scoped", SendScope: "scoped",
						},
						install: PluginInstallView{ID: "demo", Version: "1.0.0"},
					},
				})
				return record
			},
		},
	}
}

func unescapeLocation(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	location, err := url.QueryUnescape(recorder.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return location
}

// TestSharedInstallHandlersBothKinds drives the shared preview/install/process/
// autostart/log handlers through the real routes for both kinds. The per-kind
// assertions (nouns, audit actions, flash text) are exactly what the separate
// hand-written handlers used to produce.
func TestSharedInstallHandlersBothKinds(t *testing.T) {
	for _, testCase := range panelKindCases() {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			record := testCase.install(server)
			handler := server.Handler()

			previewRecorder := httptest.NewRecorder()
			handler.ServeHTTP(previewRecorder,
				multipartPackageRequest(t, testCase.base+"/install/preview", []byte("demo")))
			if previewRecorder.Code != http.StatusOK {
				t.Fatalf("preview status = %d body = %s", previewRecorder.Code, previewRecorder.Body.String())
			}
			var preview map[string]any
			if err := json.Unmarshal(previewRecorder.Body.Bytes(), &preview); err != nil {
				t.Fatal(err)
			}
			token, _ := preview["uploadToken"].(string)
			if preview["id"] != "demo" || token == "" {
				t.Fatalf("preview = %+v", preview)
			}
			expiryText, _ := preview["expiresAt"].(string)
			expiresAt, err := time.Parse(time.RFC3339Nano, expiryText)
			if err != nil || !expiresAt.After(time.Now()) {
				t.Fatalf("token expiry = %q (%v)", expiryText, err)
			}

			path, ok := server.takeUpload(token)
			if !ok {
				t.Fatal("token was not stored")
			}
			server.uploadMu.Lock()
			server.uploads[token] = pendingUpload{path: path, expires: time.Now().Add(time.Minute)}
			server.uploadMu.Unlock()

			installRecorder := httptest.NewRecorder()
			handler.ServeHTTP(installRecorder,
				formInstallRequest(testCase.base+"/install", "csrf=csrf&uploadToken="+token))
			if installRecorder.Code != http.StatusSeeOther {
				t.Fatalf("install status = %d body = %s", installRecorder.Code, installRecorder.Body.String())
			}
			if record.installs != 1 || record.installPath != path {
				t.Fatalf("install = calls %d path %q", record.installs, record.installPath)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("uploaded temp file was not removed: %v", err)
			}
			wantInstall := "已安装 demo 1.0.0，请在" + testCase.label + "卡片中启动"
			if location := unescapeLocation(t, installRecorder); !strings.Contains(location, wantInstall) {
				t.Fatalf("install flash = %q, want %q", location, wantInstall)
			}

			steps := []struct{ action, label string }{
				{"start", "启动"}, {"stop", "停止"}, {"restart", "重启"},
			}
			for _, step := range steps {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, formInstallRequest(testCase.base+"/demo/"+step.action, "csrf=csrf"))
				if recorder.Code != http.StatusSeeOther {
					t.Fatalf("%s status = %d", step.action, recorder.Code)
				}
				want := "已请求" + step.label + testCase.label
				if location := unescapeLocation(t, recorder); !strings.Contains(location, want) {
					t.Fatalf("%s flash = %q, want %q", step.action, location, want)
				}
			}
			if strings.Join(record.actions, ",") != "start,stop,restart" {
				t.Fatalf("actions = %+v", record.actions)
			}

			enabled := httptest.NewRecorder()
			handler.ServeHTTP(enabled, formInstallRequest(testCase.base+"/demo/autostart", "csrf=csrf&autostart=1"))
			if enabled.Code != http.StatusSeeOther {
				t.Fatalf("autostart on status = %d", enabled.Code)
			}
			if location := unescapeLocation(t, enabled); !strings.Contains(location, "已开启开机自启") {
				t.Fatalf("autostart on flash = %q", location)
			}
			if !record.autostarts["demo"] {
				t.Fatal("autostart on was not recorded")
			}
			disabled := httptest.NewRecorder()
			handler.ServeHTTP(disabled, formInstallRequest(testCase.base+"/demo/autostart", "csrf=csrf&autostart=0"))
			if location := unescapeLocation(t, disabled); !strings.Contains(location, "已关闭开机自启") {
				t.Fatalf("autostart off flash = %q", location)
			}
			if autostart, seen := record.autostarts["demo"]; !seen || autostart {
				t.Fatalf("autostart off was not recorded: %v %v", autostart, seen)
			}

			logs := httptest.NewRecorder()
			handler.ServeHTTP(logs, authenticatedRequest(t, testCase.base+"/demo/logs?tail=20"))
			if logs.Code != http.StatusOK || logs.Body.String() != record.logs {
				t.Fatalf("logs = %d %q", logs.Code, logs.Body.String())
			}

			events, err := server.store.ListAudit(context.Background(), 50)
			if err != nil {
				t.Fatal(err)
			}
			seen := make(map[string]bool, len(events))
			autostartDetails := make(map[string]bool)
			for _, event := range events {
				seen[event.Action] = true
				if event.Action == testCase.audit+".autostart" {
					autostartDetails[event.Detail] = true
				}
			}
			for _, action := range []string{
				".install.preview", ".install", ".start", ".stop", ".restart", ".autostart",
			} {
				if !seen[testCase.audit+action] {
					t.Fatalf("audit missing %q: %+v", testCase.audit+action, seen)
				}
			}
			if !autostartDetails["1"] || !autostartDetails["0"] {
				t.Fatalf("autostart audit details = %+v", autostartDetails)
			}
		})
	}
}

// TestSharedInstallHandlersWithoutController pins the per-kind wording used by
// the shared handlers when no controller is configured.
func TestSharedInstallHandlersWithoutController(t *testing.T) {
	for _, testCase := range panelKindCases() {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			handler := server.Handler()

			preview := httptest.NewRecorder()
			handler.ServeHTTP(preview,
				multipartPackageRequest(t, testCase.base+"/install/preview", []byte("demo")))
			if preview.Code != http.StatusServiceUnavailable {
				t.Fatalf("preview status = %d", preview.Code)
			}
			var payload map[string]string
			if err := json.Unmarshal(preview.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if want := testCase.label + "安装未配置"; payload["error"] != want {
				t.Fatalf("preview error = %q, want %q", payload["error"], want)
			}

			install := httptest.NewRecorder()
			handler.ServeHTTP(install, formInstallRequest(testCase.base+"/install", "csrf=csrf"))
			if location := unescapeLocation(t, install); !strings.Contains(location, "宿主未配置"+testCase.label+"安装") {
				t.Fatalf("install flash = %q", location)
			}

			action := httptest.NewRecorder()
			handler.ServeHTTP(action, formInstallRequest(testCase.base+"/demo/start", "csrf=csrf"))
			if location := unescapeLocation(t, action); !strings.Contains(location, "宿主未配置"+testCase.label+"进程控制") {
				t.Fatalf("process flash = %q", location)
			}

			autostart := httptest.NewRecorder()
			handler.ServeHTTP(autostart, formInstallRequest(testCase.base+"/demo/autostart", "csrf=csrf&autostart=1"))
			if location := unescapeLocation(t, autostart); !strings.Contains(location, "宿主未配置"+testCase.label+"进程控制") {
				t.Fatalf("autostart flash = %q", location)
			}

			logs := httptest.NewRecorder()
			handler.ServeHTTP(logs, authenticatedRequest(t, testCase.base+"/demo/logs"))
			if logs.Code != http.StatusServiceUnavailable ||
				logs.Body.String() != testCase.label+"进程控制未配置\n" {
				t.Fatalf("logs = %d %q", logs.Code, logs.Body.String())
			}
		})
	}
}
