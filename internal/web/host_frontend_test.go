package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// The first-run setup page carries the token the host generated so the browser
// can prefill the field; the input stays editable and nothing logs it.
func TestSetupPagePrefillsTokenInMarkup(t *testing.T) {
	server := newTestServer(t)
	raw, err := os.ReadFile(server.cfg.SetupTokenPath)
	if err != nil {
		t.Fatalf("read setup token: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		t.Fatal("setup token file is empty")
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	marker := strings.Index(body, `name="token"`)
	if marker < 0 {
		t.Fatalf("setup page has no token field: %s", body)
	}
	tag := body[strings.LastIndex(body[:marker], "<input"):]
	tag = tag[:strings.Index(tag, ">")]
	if !strings.Contains(tag, `value="`+token+`"`) {
		t.Fatalf("setup page does not prefill the token: %s", tag)
	}
	if strings.Contains(tag, "readonly") || strings.Contains(tag, "disabled") {
		t.Fatalf("the prefilled token field must stay editable: %s", tag)
	}
}

// runtimeInstallController reports one installed script plugin so the online
// card can show the runtime the installation record carries.
type runtimeInstallController struct {
	fakePluginController
}

func (runtimeInstallController) ListInstalled(context.Context) ([]PluginInstallView, error) {
	return []PluginInstallView{{
		ID: "scripted", DisplayName: "脚本插件", Version: "2.0.0",
		Runtime: pluginpkg.RuntimeScript, Engine: pluginpkg.EngineJS,
		InstalledAt: time.Now(),
	}}, nil
}

func TestPluginCardsShowRuntime(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginController(&runtimeInstallController{})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "scripted", DisplayName: "脚本插件", Version: "2.0.0", AccessMode: "blacklist",
		}}
	})

	body := page(t, server, "/plugins")
	if !strings.Contains(body, "脚本 · JS") {
		t.Fatalf("online script plugin card does not name the script runtime: %s", body)
	}
}

func TestPluginOnlineCardWithoutInstallRecordShowsProcessRuntime(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "external", DisplayName: "外部插件", AccessMode: "blacklist"}}
	})

	body := page(t, server, "/plugins")
	if !strings.Contains(body, "原生进程") {
		t.Fatal("an external plugin without an install record must be labelled 原生进程")
	}
}

func TestAdapterPageRendersInstallFormAndOfflineRecords(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterController(&fakeAdapterController{
		runner: true,
		installed: []AdapterInstallView{{
			ID: "wechat", DisplayName: "微信适配器", Version: "1.0.0", Autostart: true,
			Platform:    AdapterPlatformView{OS: "windows", Arch: "amd64"},
			InstalledAt: time.Now(),
		}},
	})

	body := page(t, server, "/adapters")
	for _, want := range []string{
		"安装适配器",
		`action="/adapters/install/preview"`,
		`data-install-kind="adapter"`,
		"已安装（离线记录）",
		"windows / amd64",
		`action="/adapters/wechat/start"`,
		`action="/adapters/wechat/uninstall"`,
		"/assets/adapters.js",
		"/assets/install.js",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("adapters page missing %q", want)
		}
	}
}

func TestAdapterOfflineStartIsDisabledWithoutRunner(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterController(&fakeAdapterController{
		runner: false,
		installed: []AdapterInstallView{{
			ID: "wechat", Version: "1.0.0", InstalledAt: time.Now(),
		}},
	})

	body := page(t, server, "/adapters")
	for _, want := range []string{
		"disabled",
		`title="需要本机 runner 才能启动，请手动启动适配器进程"`,
		"本机 runner 不可用",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("offline adapter card without runner missing %q", want)
		}
	}
}

func TestAdapterScriptsAreServed(t *testing.T) {
	server := newTestServer(t)
	for _, name := range []string{"adapters.js", "install.js"} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/assets/"+name))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", name, recorder.Code)
		}
	}
	script := readAsset(t, "adapters.js")
	for _, want := range []string{"data-adapter-name", "data-uninstall-form", "data-confirm"} {
		if !strings.Contains(script, want) {
			t.Fatalf("adapters.js missing %q", want)
		}
	}
}

// The preview renderer reads script-runtime metadata and only writes it with
// textContent, so a manifest string can never become markup.
func TestInstallScriptRendersRuntimeWithoutMarkup(t *testing.T) {
	script := readAsset(t, "install.js")
	for _, want := range []string{
		"renderAdapter", "runtimePermissions", "网络白名单", "存储配额",
		"运行限制", "脚本 · ", "原生进程",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("install.js missing %q", want)
		}
	}
	for _, forbidden := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("install.js uses %s", forbidden)
		}
	}
}
