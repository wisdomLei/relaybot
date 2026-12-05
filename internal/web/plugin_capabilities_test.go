package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// postForm sends one authenticated, CSRF-carrying form POST and returns the
// recorder so a test can inspect the redirect.
func postForm(t *testing.T, server *Server, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Referer", "/plugins")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("%s status = %d body = %s", target, recorder.Code, recorder.Body.String())
	}
	return recorder
}

func page(t *testing.T, server *Server, target string) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, target))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s status = %d", target, recorder.Code)
	}
	return recorder.Body.String()
}

// seedPending inserts the pending capability rows a plugin registration would
// produce, without needing a live session.
func seedPending(t *testing.T, server *Server, pluginID string, capabilities ...string) {
	t.Helper()
	if err := server.store.SyncPluginCapabilities(context.Background(), pluginID, capabilities); err != nil {
		t.Fatalf("seed pending: %v", err)
	}
}

func TestCapabilityDialogRendersWhilePendingAndDisappearsAfterApproval(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "reader", DisplayName: "读取器"}}
	})
	seedPending(t, server, "reader", "history.query", "message.send")

	body := page(t, server, "/plugins")
	for _, want := range []string{
		"data-capability-dialog", "插件申请宿主服务", "读取器",
		"读历史消息", "发送消息", "低", "高",
		`value="reader:history.query"`, `value="reader:message.send"`,
		"全部拒绝", "确认授权", "/assets/capabilities.js",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dialog missing %q", want)
		}
	}
	// Every switch starts switched on.
	if strings.Count(body, "data-capability-allow checked") != 2 {
		t.Fatalf("expected two switches on by default:\n%s", body)
	}
	// The dialog must not use inline script or inline handlers: CSP is 'self'.
	if strings.Contains(body, "onclick=") || strings.Contains(body, "onchange=") {
		t.Fatal("dialog used an inline event handler")
	}

	// The dialog lives in the layout, so it appears on every page, not only on
	// the plugin page.
	for _, path := range []string{"/", "/adapters", "/audit", "/data", "/messages", "/access"} {
		if body := page(t, server, path); !strings.Contains(body, "data-capability-dialog") {
			t.Fatalf("%s did not render the authorization dialog", path)
		}
	}

	// Approve one and deny the other.
	postForm(t, server, "/plugins/capabilities/approve",
		"csrf=csrf&allow=reader%3Ahistory.query")

	rows, err := server.store.ListPluginCapabilities(context.Background(), "reader")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v", rows)
	}
	for _, row := range rows {
		if !row.Decided() {
			t.Fatalf("row stayed pending: %+v", row)
		}
		want := row.Capability == "history.query"
		if row.Granted != want {
			t.Fatalf("row %s granted = %v, want %v", row.Capability, row.Granted, want)
		}
	}

	if body := page(t, server, "/plugins"); strings.Contains(body, "data-capability-dialog") {
		t.Fatal("dialog still rendered after every request was decided")
	}
	events, err := server.store.ListAudit(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Action == "plugin.permissions.approve" && event.Subject == "reader" {
			found = true
			if !strings.Contains(event.Detail, "history.query=允许") ||
				!strings.Contains(event.Detail, "message.send=拒绝") {
				t.Fatalf("approve audit detail = %q", event.Detail)
			}
		}
	}
	if !found {
		t.Fatal("approve was not audited")
	}
}

func TestCapabilityCardShowsStateAndAppliesChangesImmediately(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "reader", DisplayName: "读取器"}}
	})
	ctx := context.Background()
	seedPending(t, server, "reader", "history.query", "message.send")
	for _, capability := range []string{"history.query", "message.send"} {
		if err := server.store.SetPluginCapability(ctx, "reader", capability, true); err != nil {
			t.Fatal(err)
		}
	}

	body := page(t, server, "/plugins")
	for _, want := range []string{"宿主服务", "读历史消息", "已允许", "全部撤销", "撤销"} {
		if !strings.Contains(body, want) {
			t.Fatalf("plugin card missing %q", want)
		}
	}

	// One switch flips a single service.
	postForm(t, server, "/plugins/reader/capabilities",
		"csrf=csrf&capability=message.send&granted=0")
	rows, err := server.store.ListPluginCapabilities(ctx, "reader")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		want := row.Capability == "history.query"
		if row.Granted != want {
			t.Fatalf("after single update %s granted = %v, want %v", row.Capability, row.Granted, want)
		}
	}
	if body := page(t, server, "/plugins"); !strings.Contains(body, "已拒绝") {
		t.Fatal("card did not show the denied state")
	}

	// A service the plugin never declared cannot be switched.
	postForm(t, server, "/plugins/reader/capabilities",
		"csrf=csrf&capability=media.put&granted=1")
	if rows, _ := server.store.ListPluginCapabilities(ctx, "reader"); len(rows) != 2 {
		t.Fatalf("unknown capability created a row: %+v", rows)
	}

	// "全部撤销" denies everything and is audited.
	postForm(t, server, "/plugins/reader/capabilities/revoke", "csrf=csrf")
	rows, err = server.store.ListPluginCapabilities(ctx, "reader")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if row.Granted || !row.Decided() {
			t.Fatalf("revoke_all left %+v", row)
		}
	}
	events, err := server.store.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	actions := map[string]bool{}
	for _, event := range events {
		actions[event.Action] = true
	}
	if !actions["plugin.permissions.update"] || !actions["plugin.permissions.revoke_all"] {
		t.Fatalf("audit actions = %v", actions)
	}
}

const settingsSchema = `{
  "type": "object",
  "properties": {
    "minutes":  {"type": "integer", "title": "默认提前分钟", "description": "提前多久提醒"},
    "sound":    {"type": "boolean", "title": "提醒音"},
    "ratio":    {"type": "number", "title": "音量比例"},
    "mode":     {"type": "string", "title": "模式", "enum": ["once", "daily"]},
    "token":    {"type": "string", "title": "访问令牌", "format": "password"},
    "webhook":  {"type": "string", "title": "回调地址", "secret": true},
    "channels": {"type": "array", "title": "频道列表", "items": {"type": "string"}},
    "nested":   {"type": "object", "title": "高级", "properties": {}},
    "weird":    {"type": "null", "title": "奇怪类型"}
  }
}`

func newSettingsServer(t *testing.T) (*Server, *[]string) {
	t.Helper()
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "reminder", DisplayName: "提醒", HasSettings: true,
			SettingsSchema: json.RawMessage(settingsSchema),
		}}
	})
	pushed := make([]string, 0, 4)
	server.SetSettingsPusher(func(_ context.Context, pluginID string) error {
		pushed = append(pushed, pluginID)
		return nil
	})
	return server, &pushed
}

func TestSettingsFormSkipsUnsupportedFieldTypes(t *testing.T) {
	server, _ := newSettingsServer(t)
	body := page(t, server, "/plugins")
	for _, want := range []string{
		"默认提前分钟", "提醒音", "音量比例", "模式", "访问令牌", "回调地址",
		`name="field.minutes"`, `name="field.sound"`, `name="field.ratio"`,
		`name="field.mode"`, `name="field.token"`, `name="field.webhook"`,
		"该字段类型暂不支持", "奇怪类型",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("settings form missing %q", want)
		}
	}
	// Arrays and objects are rendered from SettingsComplex, not as flat inputs.
	if strings.Contains(body, `name="field.channels"`) || strings.Contains(body, `name="field.nested"`) {
		t.Fatal("a complex field was rendered as a flat control")
	}
	if strings.Contains(body, `name="field.weird"`) {
		t.Fatal("an unsupported field was rendered as a control")
	}
}

func TestSettingsComplexFieldsAreExposedForJSONEditing(t *testing.T) {
	server, _ := newSettingsServer(t)
	views := server.pluginViews()
	server.loadPluginSettings(context.Background(), views)
	if len(views) != 1 {
		t.Fatalf("views = %d", len(views))
	}
	complex := map[string]SettingsComplexView{}
	for _, view := range views[0].SettingsComplex {
		complex[view.Name] = view
	}
	for name, kind := range map[string]string{"channels": fieldArray, "nested": fieldObject} {
		view, ok := complex[name]
		if !ok {
			t.Fatalf("missing complex field %q", name)
		}
		if view.Kind != kind {
			t.Fatalf("%s kind = %q, want %q", name, view.Kind, kind)
		}
		if view.SchemaJSON == "" {
			t.Fatalf("%s has no schema JSON", name)
		}
		if view.Unsupported {
			t.Fatalf("%s marked unsupported", name)
		}
	}
	if complex["channels"].JSON != "[]" {
		t.Fatalf("empty array default = %q", complex["channels"].JSON)
	}
	if complex["nested"].JSON != "{}" {
		t.Fatalf("empty object default = %q", complex["nested"].JSON)
	}
}

func TestPluginsPageRendersComplexSettingsAndInstallForms(t *testing.T) {
	server, _ := newSettingsServer(t)
	body := page(t, server, "/plugins")
	for _, want := range []string{
		`action="/plugins/install/preview"`, `data-install-token`,
		`data-complex-name="channels"`, `data-complex-name="nested"`,
		`data-complex-kind="array"`, `data-complex-kind="object"`,
		`name="settings"`, `data-settings-form`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("plugins page missing %q", want)
		}
	}
	if strings.Contains(body, `name="field.channels"`) {
		t.Fatal("a complex field was rendered as a flat control")
	}
}

func TestSettingsSaveValidatesStoresAndPushesConfig(t *testing.T) {
	server, pushed := newSettingsServer(t)
	ctx := context.Background()
	const token = "token-value-1"
	const webhook = "https://hook.example/1"

	recorder := postForm(t, server, "/plugins/reminder/settings",
		"csrf=csrf&field.minutes=10&field.sound=on&field.ratio=0.5&field.mode=daily"+
			"&field.token="+token+"&field.webhook="+url.QueryEscape(webhook))
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "msg=") {
		t.Fatalf("save did not report success: %q", location)
	}
	if len(*pushed) != 1 || (*pushed)[0] != "reminder" {
		t.Fatalf("pushed = %v, want one push for reminder", *pushed)
	}

	raw, err := server.store.PluginConfigValues(ctx, "reminder")
	if err != nil || raw == nil {
		t.Fatalf("stored config = %s err = %v", raw, err)
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if values["minutes"] != float64(10) || values["sound"] != true ||
		values["ratio"] != 0.5 || values["mode"] != "daily" ||
		values["token"] != token || values["webhook"] != webhook {
		t.Fatalf("stored values = %#v", values)
	}
	if _, exists := values["channels"]; exists {
		t.Fatal("an unsupported field was stored")
	}
	// An invalid integer is reported at the top of the page, not dropped.
	recorder = postForm(t, server, "/plugins/reminder/settings",
		"csrf=csrf&field.minutes=ten&field.mode=once")
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("invalid value did not produce an error: %q", location)
	}
	raw, _ = server.store.PluginConfigValues(ctx, "reminder")
	_ = json.Unmarshal(raw, &values)
	if values["minutes"] != float64(10) {
		t.Fatalf("invalid submit overwrote the stored value: %#v", values)
	}

	// An enum value outside the declared list is rejected too.
	recorder = postForm(t, server, "/plugins/reminder/settings",
		"csrf=csrf&field.minutes=10&field.mode=weekly")
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("invalid enum did not produce an error: %q", location)
	}
}

func TestSettingsSecretsAreWriteOnlyAndCanBeCleared(t *testing.T) {
	server, pushed := newSettingsServer(t)
	ctx := context.Background()

	postForm(t, server, "/plugins/reminder/settings",
		"csrf=csrf&field.minutes=5&field.token=super-secret&field.webhook=hook-secret")

	// The stored secret never comes back to the browser.
	body := page(t, server, "/plugins")
	if strings.Contains(body, "super-secret") || strings.Contains(body, "hook-secret") {
		t.Fatal("a stored secret was rendered in the page")
	}
	if !strings.Contains(body, "已设置，不显示明文") {
		t.Fatal("secret field did not show the placeholder")
	}
	if !strings.Contains(body, `type="password"`) {
		t.Fatal("secret field was not rendered as a password input")
	}

	// An empty secret input keeps the stored value.
	postForm(t, server, "/plugins/reminder/settings",
		"csrf=csrf&field.minutes=7&field.token=&field.webhook=")
	raw, err := server.store.PluginConfigValues(ctx, "reminder")
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if values["token"] != "super-secret" || values["webhook"] != "hook-secret" {
		t.Fatalf("empty secret input lost the stored value: %#v", values)
	}
	if values["minutes"] != float64(7) {
		t.Fatalf("non-secret field was not updated: %#v", values)
	}

	// The clear button removes the field and pushes the new document.
	postForm(t, server, "/plugins/reminder/settings/clear", "csrf=csrf&field=token")
	raw, err = server.store.PluginConfigValues(ctx, "reminder")
	if err != nil {
		t.Fatal(err)
	}
	values = nil
	if err := json.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	if _, exists := values["token"]; exists {
		t.Fatalf("secret was not cleared: %#v", values)
	}
	if values["webhook"] != "hook-secret" {
		t.Fatalf("clearing one secret touched another: %#v", values)
	}
	if len(*pushed) != 3 {
		t.Fatalf("pushed = %v, want one push per write", *pushed)
	}

	// The audit row names the fields but never the values.
	events, err := server.store.ListAudit(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if strings.Contains(event.Detail, "super-secret") || strings.Contains(event.Detail, "hook-secret") {
			t.Fatalf("audit leaked a secret: %+v", event)
		}
	}
}

func TestSettingsAreRejectedForAPluginWithoutSchema(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声"}}
	})
	recorder := postForm(t, server, "/plugins/echo/settings", "csrf=csrf&field.x=1")
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("save without a schema was accepted: %q", location)
	}
	if raw, _ := server.store.PluginConfigValues(context.Background(), "echo"); raw != nil {
		t.Fatalf("config stored without a schema: %s", raw)
	}
}
