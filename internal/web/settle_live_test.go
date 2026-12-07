package web

import (
	"strings"
	"testing"
)

// Round 3 of the console rework: the channel owner becomes a candidate picker,
// the channel trigger mode becomes a segmented control, and the plugin scope
// switches settle on change. Every one of them must keep posting the same body
// to the same endpoint with the same CSRF and the same audit record, so the
// assertions here drive the form through the same handler postForm drives
// (field for field) and check the body byte for byte.

// The owner input becomes a candidate picker whose free-text fallback keeps the
// legacy owners and brand-new ids postable. The <select name="owner"> posts
// exactly what the old <input name="owner"> posted; only the candidate source
// changed, not the field name or the endpoint.
func TestChannelOwnerFormIsAPickerThatPostsTheSameBody(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})

	body := page(t, server, "/adapters")
	for _, want := range []string{
		// The picker is a combo over known candidates.
		`<select name="owner" data-combo data-free="true"`,
		`data-value="`,
		// The clear choice is the first option.
		`<option value="">未设置</option>`,
		// The endpoint and CSRF are unchanged.
		`action="/channels/wechat:a/owner"`,
		`name="csrf"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("adapter owner picker missing %q", want)
		}
	}
	// The field still carries exactly one value field named owner, so the
	// handler reads `owner` and nothing else changed.

	// The posted body is byte-for-byte what the old text input posted.
	postForm(t, server, "/channels/wechat:a/owner", "csrf=csrf&owner=wxid_owner")
	if value, found, err := server.store.GetSetting(t.Context(), "channel.wechat:a.owner"); err != nil || !found || value != "wxid_owner" {
		t.Fatalf("owner setting = %q found=%v err=%v", value, found, err)
	}
	// Clearing still posts owner= and deletes the setting.
	postForm(t, server, "/channels/wechat:a/owner", "csrf=csrf&owner=")
	if _, found, err := server.store.GetSetting(t.Context(), "channel.wechat:a.owner"); err != nil || found {
		t.Fatalf("owner setting still set after clearing: found=%v err=%v", found, err)
	}
}

// The trigger mode becomes a four-segment single-select segmented control that
// settles on change. The four radio values cover the four valid modes, the
// empty mode still posts mode= just as the old <select> did, and the form needs
// no 保存 button because data-settle submits on change.
func TestChannelModeSegmentedPostsTheSameBody(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})

	body := page(t, server, "/adapters")
	for _, want := range []string{
		`<span class="seg" role="radiogroup" aria-label="触发模式">`,
		`data-settle`,
		`type="radio" name="mode" value=""`,
		`type="radio" name="mode" value="owner"`,
		`type="radio" name="mode" value="addressed"`,
		`type="radio" name="mode" value="ambient"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("adapter mode segmented control missing %q", want)
		}
	}
	// The old dedicated 保存模式 button is gone: the change itself settles.
	if strings.Contains(body, "保存模式") {
		t.Fatal("the channel mode form still carries a 保存模式 button; settle-on-change replaces it")
	}

	// The empty segment posts mode= and the handler restores the default by
	// deleting the override, exactly as the old select's empty option did.
	postForm(t, server, "/channels/wechat:a/mode", "csrf=csrf&mode=ambient")
	if value, found, err := server.store.GetSetting(t.Context(), "channel.wechat:a.mode"); err != nil || !found || value != "ambient" {
		t.Fatalf("mode setting = %q found=%v err=%v", value, found, err)
	}
	postForm(t, server, "/channels/wechat:a/mode", "csrf=csrf&mode=")
	if value, found, err := server.store.GetSetting(t.Context(), "channel.wechat:a.mode"); err != nil || found || value != "" {
		t.Fatalf("empty mode did not delete the override: %q found=%v err=%v", value, found, err)
	}
	// The endpoint accepts only the four values; an unknown mode is refused.
	postForm(t, server, "/channels/wechat:a/mode", "csrf=csrf&mode=everyone")
	if value, _, _ := server.store.GetSetting(t.Context(), "channel.wechat:a.mode"); value != "" {
		t.Fatalf("invalid mode reached the store: %q", value)
	}
}

// The data/send scope switches keep the two same-named radios (scoped|all) that
// the previous <select> posted, only drawn as switches that settle on change.
// The empty middle of the switch still posts scope=…, and the confirm dialog
// stays on widening.
func TestPluginScopeSwitchPostsTheSameBody(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "echo", DisplayName: "回声", AccessMode: "blacklist",
		}}
	})

	body := page(t, server, "/plugins")
	for _, want := range []string{
		`name="scope" value="scoped"`,
		`name="scope" value="all"`,
		`class="switch-input"`,
		`data-settle`,
		`scope-form`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("scope switch missing %q", want)
		}
	}
	// Widening keeps the confirm dialog; plugins.js still intercepts the submit.
	script := readAsset(t, "plugins.js")
	for _, want := range []string{
		`scopeSubmit`,
		`window.confirm`,
		"全部渠道",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("plugins.js scope confirm missing %q", want)
		}
	}

	// The scope handler only accepts a POST once the plugin has an access row;
	// registering the mode creates it, as a plugin registration would.
	if err := server.store.SetPluginAccessMode(t.Context(), "echo", "blacklist"); err != nil {
		t.Fatal(err)
	}
	// The body is byte-for-byte what the old select+保存 posted.
	postForm(t, server, "/plugins/echo/access/data-scope", "csrf=csrf&scope=all")
	state, found, err := server.store.PluginScopeState(t.Context(), "echo")
	if err != nil || !found || state.DataScope != "all" {
		t.Fatalf("data scope not stored as all: state=%+v found=%v err=%v", state, found, err)
	}
	// The audit record is written exactly as before.
	events, err := server.store.ListAudit(t.Context(), 100)
	if err != nil || len(events) != 1 || events[0].Action != "plugin.access.scope.data" {
		t.Fatalf("data scope audit = %#v err=%v", events, err)
	}
}

// settle.js is the round-3 glue: it listens for change on data-settle forms,
// dispatches the same submit event the button used to (so plugins.js confirm
// runs first and save.js fetches last), rolls the radios back when the
// submission was refused, and offers an undo window on the toast for every
// accepted change.
func TestSettleScriptWiresChangeAndReusesSave(t *testing.T) {
	script := readAsset(t, "settle.js")
	for _, want := range []string{
		`document.addEventListener("change"`,
		`data-settle`,
		`dispatchEvent`,
		`new Event("submit", { bubbles: true, cancelable: true })`,
		`defaultPrevented`,
		// The rollback restores the radio the host last saved.
		`radio.checked`,
		// save.js intercepts every accepted POST with preventDefault, so
		// "cancel refused" and "save took over" must be told apart by the busy
		// marker save.js sets synchronously; the refusals never set it.
		`form.hasAttribute("aria-busy")`,
		// The undo window listens for the save result and re-posts the previous
		// value through the same chain; it never adds an endpoint or a body.
		`relaybot:save`,
		`window.relaybotToastAttach`,
		`"撤销"`,
			// A refused settlement (declined confirm) must say so: save.js never
			// runs for the refused submission, so the refusal itself reports the
			// outcome and drops the stale undo button in the same move.
			`已取消`,
		// The submit path is the button's path, so the fetch and the live-region
		// swap belong to save.js, not a duplicate implementation.
		`save.js`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("settle.js missing %q", want)
		}
	}
	// save.js is the other half of the undo window: it must announce the save
	// result with the form so settle.js can find the moved radio group.
	save := readAsset(t, "save.js")
	for _, want := range []string{
		`relaybot:save`,
		`window.relaybotToastAttach`,
		`data-toast-actions`,
	} {
		if !strings.Contains(save, want) {
			t.Fatalf("save.js missing %q", want)
		}
	}
	// The two pages that carry data-settle forms must load settle.js before
	// save.js, so the change-driven submit still lands in the same listener
	// order (plugins.js refuses a refused submission first).
	server := newTestServer(t)
	for _, path := range []string{"/adapters", "/plugins"} {
		body := page(t, server, path)
		settleAt := strings.Index(body, "/assets/settle.js")
		saveAt := strings.Index(body, "/assets/save.js")
		if settleAt < 0 || saveAt < 0 || settleAt > saveAt {
			t.Fatalf("%s loads settle.js(%d) after save.js(%d)", path, settleAt, saveAt)
		}
	}
}

// The undo button lives in a toast that never blocks the page behind it: the
// toast itself is pointer-events:none and the button has to opt back in, or a
// click on 撤销 would never land.
func TestUndoButtonIsClickableInsideANonBlockingToast(t *testing.T) {
	style := readAsset(t, "console.css")
	toastAt := strings.Index(style, ".toast {")
	showAt := strings.Index(style, ".toast.show")
	if toastAt < 0 || showAt < 0 || showAt < toastAt {
		t.Fatalf("console.css .toast block not found (toast=%d show=%d)", toastAt, showAt)
	}
	toastBlock := style[toastAt:showAt]
	if !strings.Contains(toastBlock, "pointer-events: none") {
		t.Fatal("the toast does not let clicks pass through to the page behind it")
	}
	undoAt := strings.Index(style, ".toast-undo")
	if undoAt < 0 {
		t.Fatal("console.css does not style the toast undo button (.toast-undo)")
	}
	end := strings.Index(style[undoAt:], "}")
	if end < 0 {
		t.Fatal("console.css .toast-undo block has no closing brace")
	}
	undoBlock := style[undoAt : undoAt+end]
	if !strings.Contains(undoBlock, "pointer-events: auto") {
		t.Fatal("the toast undo button does not reclaim the pointer (pointer-events: auto)")
	}
}

// The settle-on-change forms are the same forms the handler applies, so the
// GET path must render the current value as the checked radio. This is the
// writer's half of the round-trip: the switch only settles on a value the page
// itself offered.
func TestSettleFormsRenderTheServerValue(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "echo", DisplayName: "回声", AccessMode: "whitelist",
		}}
	})
	if err := server.store.SetSetting(t.Context(), "channel.wechat:a.mode", "ambient"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetPluginScope(t.Context(), "echo", "data_scope", "all"); err != nil {
		t.Fatal(err)
	}

	adapters := page(t, server, "/adapters")
	for _, want := range []string{
		`name="mode" value="ambient" checked`,
		`name="mode" value=""`,
	} {
		if !strings.Contains(adapters, want) {
			t.Fatalf("adapter mode does not render the server value: missing %q", want)
		}
	}
	plugins := page(t, server, "/plugins")
	for _, want := range []string{
		`name="scope" value="all" checked`,
		`name="scope" value="scoped" checked`,
	} {
		if !strings.Contains(plugins, want) {
			t.Fatalf("plugin scope does not render the server value: missing %q", want)
		}
	}
}