package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
)

func authenticatedRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	return request
}

func TestOverviewRendersHostChannelAndPluginStatus(t *testing.T) {
	server := newTestServer(t)
	registry := channelstatus.New()
	registry.Set("wechat:a", channel.AccountStatus{
		Account: channel.Account{ID: "wxid_a", Name: "机器人 A"},
		State:   channel.AccountOnline,
	})
	server.SetChannelStatus(registry)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器", Version: "1.2.0",
			Since: time.Now(),
			Channels: []AdapterChannelView{{
				ID: "wechat:a", Name: "主号", AccountID: "wxid_a", AccountName: "机器人 A",
			}},
		}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "echo", DisplayName: "回声", Version: "0.3.0", Trigger: "/echo",
			AccessMode: "whitelist", Tools: []ToolView{{Name: "say"}},
		}}
	})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{"宿主状态", "渠道状态", "插件状态", "微信适配器", "机器人 A", "回声", "白名单"} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview missing %q", want)
		}
	}
	if strings.Contains(body, "消息总数") {
		t.Fatal("overview must not show message traffic")
	}
}

func TestAdaptersAndPluginsPagesRender(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器", Version: "1.2.0",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号", AccountID: "wxid_a"}},
		}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{
			ID: "echo", DisplayName: "回声", Trigger: "/echo", Observers: true,
			AccessMode: "blacklist", Tools: []ToolView{{
				Name: "say", Description: "复读",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`),
			}},
		}}
	})

	cases := []struct {
		path string
		want []string
	}{
		{"/adapters", []string{"微信适配器", "主号", "wxid_a", "未知"}},
		{"/plugins", []string{
			"回声", "/echo", "观察消息", "黑名单", "say", "复读",
			"/assets/tools.js", `data-tool-plugin="echo"`, `data-tool-name="say"`,
			`data-tool-schema="{&#34;type&#34;:&#34;object&#34;`, "data-tool-run", "data-tool-csrf",
		}},
	}
	for _, testCase := range cases {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, testCase.path))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", testCase.path, recorder.Code)
		}
		body := recorder.Body.String()
		for _, want := range testCase.want {
			if !strings.Contains(body, want) {
				t.Fatalf("%s missing %q", testCase.path, want)
			}
		}
	}
}

func TestStatusAPIShape(t *testing.T) {
	server := newTestServer(t)
	registry := channelstatus.New()
	registry.Set("wechat:a", channel.AccountStatus{
		Account: channel.Account{ID: "wxid_a"}, State: channel.AccountOnline,
	})
	server.SetChannelStatus(registry)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", AccessMode: "blacklist"}}
	})
	if err := server.store.SetPluginScope(context.Background(), "echo", "data_scope", "all"); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/api/status"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload struct {
		Host struct {
			Version string `json:"version"`
			Uptime  string `json:"uptime"`
		} `json:"host"`
		AdapterProcesses []AdapterProcessView `json:"adapterProcesses"`
		Plugins          []PluginView         `json:"plugins"`
		Counts           struct {
			Channels       int `json:"channels"`
			ChannelsOnline int `json:"channelsOnline"`
			Plugins        int `json:"plugins"`
		} `json:"counts"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Host.Version != panelVersion || payload.Host.Uptime == "" {
		t.Fatalf("host = %#v", payload.Host)
	}
	if payload.Counts.Channels != 1 || payload.Counts.ChannelsOnline != 1 || payload.Counts.Plugins != 1 {
		t.Fatalf("counts = %#v", payload.Counts)
	}
	if len(payload.Plugins) != 1 || payload.Plugins[0].AccessLabel != "黑名单" {
		t.Fatalf("plugins = %#v", payload.Plugins)
	}
	plugin := payload.Plugins[0]
	if plugin.DataScope != "all" || plugin.DataScopeLabel != "全部渠道" ||
		plugin.SendScope != "scoped" || plugin.SendScopeLabel != "仅会话名单" {
		t.Fatalf("plugin scopes = %#v", plugin)
	}
}

func TestAssetScriptsRevalidate(t *testing.T) {
	server := newTestServer(t)
	for _, path := range []string{"/assets/plugins.js", "/assets/tools.js", "/assets/combo.js", "/assets/theme.js"} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, path))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, recorder.Code)
		}
		if cache := recorder.Header().Get("Cache-Control"); cache != "no-cache" {
			t.Fatalf("%s cache = %q, want no-cache", path, cache)
		}
	}
}

func TestChannelSettingsRoundTrip(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})

	post := func(target, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Referer", "/adapters")
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("%s status = %d body = %s", target, recorder.Code, recorder.Body.String())
		}
		return recorder
	}

	post("/channels/wechat:a/owner", "csrf=csrf&owner=wxid_owner")
	if value, found, err := server.store.GetSetting(t.Context(), "channel.wechat:a.owner"); err != nil || !found || value != "wxid_owner" {
		t.Fatalf("owner setting = %q found=%v err=%v", value, found, err)
	}
	post("/channels/wechat:a/mode", "csrf=csrf&mode=ambient")
	if value, found, err := server.store.GetSetting(t.Context(), "channel.wechat:a.mode"); err != nil || !found || value != "ambient" {
		t.Fatalf("mode setting = %q found=%v err=%v", value, found, err)
	}

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/adapters"))
	body := page.Body.String()
	for _, want := range []string{"wxid_owner", "全部消息", "当前：全部消息"} {
		if !strings.Contains(body, want) {
			t.Fatalf("adapters page missing %q", want)
		}
	}

	post("/channels/wechat:a/mode", "csrf=csrf&mode=everyone")
	if value, _, _ := server.store.GetSetting(t.Context(), "channel.wechat:a.mode"); value != "ambient" {
		t.Fatalf("invalid mode overwrote setting: %q", value)
	}
	post("/channels/missing:channel/owner", "csrf=csrf&owner=someone")
	if _, found, _ := server.store.GetSetting(t.Context(), "channel.missing:channel.owner"); found {
		t.Fatal("settings written for an unregistered channel")
	}
}

func TestAccessPageManagesConversationOverrides(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})
	post := func(target, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Referer", "/access")
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("%s status = %d body = %s", target, recorder.Code, recorder.Body.String())
		}
		return recorder
	}

	post("/access/conversations", "csrf=csrf&channel=wechat:a&conversation=wechat:a/123@chatroom&mode=ambient")
	key := "conversation.wechat:a/123@chatroom.mode"
	if value, found, err := server.store.GetSetting(t.Context(), key); err != nil || !found || value != "ambient" {
		t.Fatalf("override = %q found=%v err=%v", value, found, err)
	}

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/access"))
	if body := page.Body.String(); !strings.Contains(body, "wechat:a/123@chatroom") || !strings.Contains(body, "全部消息") {
		t.Fatal("access page missing conversation override")
	}

	post("/access/conversations", "csrf=csrf&channel=wechat:a&conversation=other:b/1&mode=owner")
	if _, found, _ := server.store.GetSetting(t.Context(), "conversation.other:b/1.mode"); found {
		t.Fatal("override accepted for a conversation outside the channel")
	}

	post("/access/conversations/delete", "csrf=csrf&conversation=wechat:a/123@chatroom")
	if _, found, _ := server.store.GetSetting(t.Context(), key); found {
		t.Fatal("override was not deleted")
	}
}

func TestPluginAccessEditing(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", Channels: []AdapterChannelView{{ID: "wechat:a", Name: "主号"}},
		}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声", AccessMode: "blacklist"}}
	})
	post := func(target, body string) {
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
	}

	post("/plugins/echo/access/mode", "csrf=csrf&mode=whitelist")
	if mode, _, found, err := server.store.PluginAccess(t.Context(), "echo"); err != nil || !found || mode != "whitelist" {
		t.Fatalf("mode = %q found=%v err=%v", mode, found, err)
	}
	post("/plugins/echo/access/scopes", "csrf=csrf&conversation=wechat:a/123@chatroom")
	_, scopes, _, err := server.store.PluginAccess(t.Context(), "echo")
	if err != nil || len(scopes) != 1 || scopes[0] != "wechat:a/123@chatroom" {
		t.Fatalf("scopes = %#v err=%v", scopes, err)
	}

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/plugins"))
	body := page.Body.String()
	for _, want := range []string{"wechat:a/123@chatroom", "白名单"} {
		if !strings.Contains(body, want) {
			t.Fatalf("plugins page missing %q", want)
		}
	}

	post("/plugins/echo/access/scopes", "csrf=csrf&conversation=missing:b/1")
	if _, scopes, _, _ := server.store.PluginAccess(t.Context(), "echo"); len(scopes) != 1 {
		t.Fatalf("scope added for an unregistered channel: %#v", scopes)
	}
	post("/plugins/echo/access/scopes/delete", "csrf=csrf&conversation=wechat:a/123@chatroom")
	if _, scopes, _, _ := server.store.PluginAccess(t.Context(), "echo"); len(scopes) != 0 {
		t.Fatalf("scope not deleted: %#v", scopes)
	}
}

func TestAuditPageListsAndFiltersEvents(t *testing.T) {
	server := newTestServer(t)
	if err := server.store.AddAudit(t.Context(), "admin", "channel.mode.update", "wechat:a", "ambient"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.AddAudit(t.Context(), "admin", "plugin.access.set", "echo", "blacklist"); err != nil {
		t.Fatal(err)
	}

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/audit"))
	body := page.Body.String()
	for _, want := range []string{"channel.mode.update", "plugin.access.set", "wechat:a"} {
		if !strings.Contains(body, want) {
			t.Fatalf("audit page missing %q", want)
		}
	}

	filtered := httptest.NewRecorder()
	server.Handler().ServeHTTP(filtered, authenticatedRequest(t, "/audit?action=plugin"))
	filteredBody := filtered.Body.String()
	if !strings.Contains(filteredBody, "plugin.access.set") {
		t.Fatal("audit filter dropped the matching action")
	}
	if strings.Contains(filteredBody, ">ambient<") {
		t.Fatal("audit filter kept a non-matching action")
	}
}

func TestExtensionProtocolIsMountedOnPanelPort(t *testing.T) {
	server := newTestServer(t)
	server.SetExtensionHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ext " + r.URL.Path))
	}))

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/register", nil))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "ext /v1/register" {
		t.Fatalf("status = %d body = %q", recorder.Code, recorder.Body.String())
	}

	// The mounted protocol must not shadow the console, and console routes stay
	// behind the session check.
	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/"))
	if page.Code != http.StatusOK {
		t.Fatalf("dashboard status = %d", page.Code)
	}
	anonymous := httptest.NewRecorder()
	server.Handler().ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/", nil))
	if anonymous.Code != http.StatusSeeOther || anonymous.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous dashboard status = %d location = %q", anonymous.Code, anonymous.Header().Get("Location"))
	}
}

func TestStatusPagesRenderEmptyState(t *testing.T) {
	server := newTestServer(t)
	cases := []struct {
		path string
		want string
	}{
		{"/", "还没有渠道"},
		{"/adapters", "没有适配器在线"},
		{"/plugins", "没有插件在线"},
		{"/access", "没有会话级覆盖"},
		{"/audit", "没有审计记录"},
	}
	for _, testCase := range cases {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, testCase.path))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", testCase.path, recorder.Code)
		}
		if body := recorder.Body.String(); !strings.Contains(body, testCase.want) {
			t.Fatalf("%s missing empty state %q", testCase.path, testCase.want)
		}
	}
}

func TestPluginsPageMarksStatusPollTargets(t *testing.T) {
	server := newTestServer(t)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, "data-plugin-empty") {
		t.Fatal("empty plugin page does not mark the status-poll target")
	}

	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", DisplayName: "回声"}}
	})
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, `data-plugin-online="1"`) {
		t.Fatal("online plugin card does not mark itself for status polling")
	}
}

func TestMessagesPageOffersChannelFilter(t *testing.T) {
	server := newTestServer(t)
	registry := channelstatus.New()
	registry.Set("wechat:a", channel.AccountStatus{
		Account: channel.Account{ID: "wxid_a", Name: "机器人 A"}, State: channel.AccountOnline,
	})
	server.SetChannelStatus(registry)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages?channel=wechat:a"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "全部渠道") || !strings.Contains(body, "wechat:a") {
		t.Fatal("messages page missing channel filter")
	}
	if !strings.Contains(body, "触发插件") || !strings.Contains(body, "渠道") {
		t.Fatal("messages page missing channel or trigger columns")
	}
}
