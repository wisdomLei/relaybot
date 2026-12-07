package web

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// save.js intercepts every state-changing form on the adapter, plugin and
// access pages so a save no longer reloads the whole document. The behaviour
// rests on a few markers the templates and the script agree on; if either side
// drops one, the page silently falls back to a full reload, which is exactly
// the bug this replaces. These assertions are the cheap guard.

// The script must be reachable under the name the layout asks for.
func TestSaveScriptIsServed(t *testing.T) {
	server := newTestServer(t)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/assets/save.js"))
	if recorder.Code != 200 {
		t.Fatalf("save.js status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		// The submission path: the redirect is followed inside fetch, never by
		// the browser, so the document is not torn down.
		`redirect: "follow"`,
		`event.preventDefault()`,
		`credentials: "same-origin"`,
		// The regions are replaced from the fresh HTML, so the host stays the
		// single source of truth for what a save changed.
		"data-live-region",
		"replaceWith",
		// data.js calls this name and nothing ever defined it.
		"window.relaybotToast = toast",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("save.js missing %q", want)
		}
	}
	// A full reload is the bug; the script must never ask for one. Reading
	// window.location to resolve the redirect URL is fine, assigning to it or
	// reloading is not.
	for _, forbidden := range []string{
		"location.reload", "location.assign", "location.replace",
		"location.href =", "window.location.href =",
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("save.js navigates the page (%q); a save must not reload it", forbidden)
		}
	}
}

// The three pages must load the script, and it must come after the page
// scripts whose confirm dialogs refuse submissions first.
func TestConsolePagesLoadSaveScriptLast(t *testing.T) {
	server := newTestServer(t)
	for _, path := range []string{"/adapters", "/plugins", "/access"} {
		body := page(t, server, path)
		saveAt := strings.Index(body, "/assets/save.js")
		if saveAt < 0 {
			t.Fatalf("%s does not load save.js", path)
		}
		for _, earlier := range []string{"/assets/adapters.js", "/assets/plugins.js", "/assets/install.js"} {
			if at := strings.Index(body, earlier); at > saveAt {
				t.Fatalf("%s loads %s after save.js; save.js must listen last", path, earlier)
			}
		}
	}
}

// Every form whose save the script intercepts needs somewhere to report the
// outcome, and the value-changing regions need to be marked for the swap.
func TestSaveTargetsCarryHintAndLiveRegion(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声", AccessMode: "blacklist"}}
	})
	// The capability table and its revoke form only render once the plugin has
	// applied for at least one host service.
	seedPending(t, server, "echo", "history.query")

	cases := []struct {
		path  string
		forms []string
	}{
		{"/adapters", []string{"/channels/wechat:a/owner", "/channels/wechat:a/mode"}},
		{"/plugins", []string{
			"/plugins/echo/access/mode", "/plugins/echo/access/scopes",
			"/plugins/echo/access/data-scope", "/plugins/echo/access/send-scope",
			"/plugins/echo/capabilities/revoke",
		}},
		{"/access", []string{"/access/conversations"}},
	}
	for _, testCase := range cases {
		body := page(t, server, testCase.path)
		for _, action := range testCase.forms {
			at := strings.Index(body, `action="`+action+`"`)
			if at < 0 {
				t.Fatalf("%s is missing the form %s", testCase.path, action)
			}
			form := body[at:]
			if end := strings.Index(form, "</form>"); end > 0 {
				form = form[:end]
			}
			if !strings.Contains(form, "data-save-hint") {
				t.Fatalf("%s form %s has no inline save hint", testCase.path, action)
			}
		}
	}

	// The regions a save repaints in place.
	adapters := page(t, server, "/adapters")
	if !strings.Contains(adapters, `data-live-region="adapter-mode"`) {
		t.Fatal("adapters page does not mark the channel mode label as a live region")
	}
	plugins := page(t, server, "/plugins")
	for _, want := range []string{
		`data-live-region="plugin-data-scope"`,
		`data-live-region="plugin-send-scope"`,
		`data-live-region="plugin-scopes"`,
		`data-live-region="plugin-capabilities"`,
	} {
		if !strings.Contains(plugins, want) {
			t.Fatalf("plugins page missing %q", want)
		}
	}
	access := page(t, server, "/access")
	if !strings.Contains(access, `data-live-region="access-overrides"`) {
		t.Fatal("access page does not mark the override table as a live region")
	}
}

// A table that carries data needs a frame to scroll in. Framing it by putting a
// border and border-radius on the table itself forces display:table, which
// stops the table from shrinking and pushed the access page 166px past a phone
// viewport. The frame has to be a wrapper.
func TestDataTablesAreFramedByAWrapper(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声", AccessMode: "blacklist"}}
	})
	if err := server.store.SetSetting(t.Context(),
		"conversation.wechat:a/123@chatroom.mode", "ambient"); err != nil {
		t.Fatal(err)
	}
	// PluginAccess only reports scopes once a plugin_access row exists, so the
	// mode has to be set before the scope list becomes visible to the page.
	if err := server.store.SetPluginAccessMode(t.Context(), "echo", "blacklist"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.AddPluginAccessScope(t.Context(),
		"echo", "wechat:a/123@chatroom"); err != nil {
		t.Fatal(err)
	}
	seedPending(t, server, "echo", "history.query")

	// The access override table, the plugin scope table and the capability
	// table all carry data; each one must sit inside a .table-frame.
	for _, testCase := range []struct {
		path   string
		region string
	}{
		{"/access", "access-overrides"},
		{"/plugins", "plugin-scopes"},
		{"/plugins", "plugin-capabilities"},
	} {
		body := page(t, server, testCase.path)
		at := strings.Index(body, `data-live-region="`+testCase.region+`"`)
		if at < 0 {
			t.Fatalf("%s is missing the region %s", testCase.path, testCase.region)
		}
		before := body[:at]
		if open := strings.LastIndex(before, `<div class="table-frame">`); open < 0 {
			t.Fatalf("%s region %s is not wrapped in a .table-frame", testCase.path, testCase.region)
		}
	}

	// The stylesheet must not style a bare table as a frame.
	style := readAsset(t, "console.css")
	if strings.Contains(style, ".card > table") || strings.Contains(style, ".entity-body > table") {
		t.Fatal("stylesheet still frames a bare table; use the .table-frame wrapper")
	}
	if !strings.Contains(style, ".table-frame") {
		t.Fatal("stylesheet does not define .table-frame")
	}
	// The page must actually load that stylesheet, or none of the above holds.
	layout := readTemplate(t, "layout.html")
	if !strings.Contains(layout, `/assets/console.css?v=`) {
		t.Fatal("layout does not link the console stylesheet")
	}
	if strings.Contains(layout, "<style>") {
		t.Fatal("layout still carries an inline stylesheet; the rules belong in assets/console.css")
	}
}

// A form whose result changes the page's structure keeps the plain submit:
// swapping marked regions cannot express a plugin going offline or a login
// flow changing state. Those forms opt out explicitly rather than being left
// to chance.
func TestStructuralFormsOptOutOfLiveSave(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号", LoginModes: []string{"qr"}}},
		}}
	})
	// An installed-but-offline adapter always renders its uninstall form,
	// without needing a managed online process.
	server.SetAdapterController(&fakeAdapterController{
		runner: true,
		installed: []AdapterInstallView{{
			ID: "offline-adapter", DisplayName: "离线适配器", Version: "1.0.0", InstalledAt: time.Now(),
		}},
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声", AccessMode: "blacklist"}}
	})
	seedPending(t, server, "echo", "history.query")

	for _, testCase := range []struct {
		path   string
		action string
	}{
		{"/adapters", "/adapters/offline-adapter/uninstall"},
		{"/adapters", "/adapters/offline-adapter/start"},
		{"/adapters", "/channels/wechat:a/login/start"},
		{"/adapters", "/channels/wechat:a/login/cancel"},
		{"/adapters", "/channels/wechat:a/login/submit"},
		{"/plugins", "/plugins/echo/uninstall"},
	} {
		body := page(t, server, testCase.path)
		at := strings.Index(body, `action="`+testCase.action+`"`)
		if at < 0 {
			t.Fatalf("%s is missing the form %s", testCase.path, testCase.action)
		}
		tag := body[at:]
		if end := strings.Index(tag, ">"); end > 0 {
			tag = tag[:end]
		}
		if !strings.Contains(tag, "data-live-off") {
			t.Fatalf("%s form %s changes page structure but is not marked data-live-off",
				testCase.path, testCase.action)
		}
	}
}
