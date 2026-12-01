package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"relaybot/internal/config"
	"relaybot/internal/directory"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/security"
	"relaybot/internal/store"
)

type fakeAdmin struct {
	calls   []domain.AdminRequest
	results map[string]domain.AdminResponse
}

func (f *fakeAdmin) CallAdmin(_ context.Context, _ string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	var admin domain.AdminRequest
	if err := json.Unmarshal(request.Payload, &admin); err != nil {
		return pluginabi.CapabilityResult{}, err
	}
	f.calls = append(f.calls, admin)
	response, ok := f.results[admin.Action]
	if !ok {
		response = domain.AdminResponse{OK: true}
	}
	payload, err := json.Marshal(response)
	if err != nil {
		return pluginabi.CapabilityResult{}, err
	}
	return pluginabi.CapabilityResult{ContentType: "application/json", Payload: payload}, nil
}

func (f *fakeAdmin) last(action string) (domain.AdminRequest, bool) {
	for index := len(f.calls) - 1; index >= 0; index-- {
		if f.calls[index].Action == action {
			return f.calls[index], true
		}
	}
	return domain.AdminRequest{}, false
}

// consoleTestGroupIDs mimics the WeChat policy for panel tests. The platform
// only sees a directory.IDPolicy, so the test supplies its own.
type consoleTestGroupIDs struct{}

func (consoleTestGroupIDs) NormalizeGroupID(value string) string {
	value = strings.TrimSpace(value)
	const suffix = "@chatroom"
	if len(value) > len(suffix) && strings.EqualFold(value[len(value)-len(suffix):], suffix) {
		return value[:len(value)-len(suffix)] + suffix
	}
	return value
}

func (consoleTestGroupIDs) IsGroupID(value string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(value)), "@chatroom")
}

func (consoleTestGroupIDs) IsMemberID(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "wxid_")
}

func newConsoleTestServer(t *testing.T, admin *fakeAdmin) *Server {
	t.Helper()
	return newConsoleTestServerWithManifest(t, admin, "")
}

func newConsoleTestServerWithManifest(t *testing.T, admin *fakeAdmin, manifest string) *Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "console.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.CreateAdminSession(ctx, store.AdminSession{
		TokenHash: security.HashToken(testSessionToken),
		CSRF:      testCSRF,
		Actor:     "admin",
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	if err := st.UpsertPlugin(ctx, domain.Plugin{
		ID: "archive", Name: "史官插件", Version: "1.2.0", Status: "running",
		ManifestJSON: manifest,
	}); err != nil {
		t.Fatalf("upsert plugin: %v", err)
	}
	pages, err := parseTemplates()
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	return &Server{
		cfg:    config.Config{PluginsDir: filepath.Join(t.TempDir(), "plugins")},
		store:  st,
		admin:  admin,
		dir:    directory.New(st, consoleTestGroupIDs{}),
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		pages:  pages,
		limits: make(map[string][]time.Time),
	}
}

func consoleRequest(method, target string) *http.Request {
	request := httptest.NewRequest(method, target, nil)
	request.SetPathValue("id", "archive")
	return request
}

func consoleFormRequest(target string, values url.Values) *http.Request {
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("id", "archive")
	return request
}

func TestConsoleDefaultViewShowsAllScopes(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"scopes": {
			OK: true,
			Scopes: []domain.AdminScope{
				{ID: "room@chatroom", ChatType: "group", Title: "测试群", Pending: 2, Approved: 5},
				{ID: "wxid_friend", ChatType: "private", Pending: 1, Approved: 0},
			},
			Tags: []domain.AdminTag{{Name: "风景", Count: 3}},
		},
		"entries": {
			OK: true, Total: 8,
			Entries: []domain.AdminEntryView{{
				ID: "e1", Scope: "room@chatroom", ChatType: "group", ScopeTitle: "测试群",
				Tags: []string{"风景"}, Status: "pending", SenderName: "张三",
				CreatedAt: time.Now(), Asset: "blobs/e1.bin", Thumb: "thumbs/e1.jpg",
			}},
		},
	}}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	server.handlePluginConsole(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console"), store.AdminSession{Actor: "admin", CSRF: testCSRF})

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	entriesCall, ok := admin.last("entries")
	if !ok {
		t.Fatal("console did not request entries")
	}
	if entriesCall.Scope != "" || entriesCall.Status != "" || entriesCall.Tag != "" {
		t.Fatalf("default filters = %+v", entriesCall)
	}
	if entriesCall.Limit != consolePageSize || entriesCall.Offset != 0 {
		t.Fatalf("default paging = %+v", entriesCall)
	}
	body := recorder.Body.String()
	for _, marker := range []string{
		"全部会话", "待审批", "已入库", "测试群",
		`form="batch-form"`, "/plugins/archive/console/asset?path=",
		"/plugins/archive/console/decision", "/plugins/archive/console/tags",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("body does not contain %q", marker)
		}
	}
	if strings.Contains(body, "onsubmit=") || strings.Contains(body, "onchange=") {
		t.Fatal("console must not rely on inline event handlers under CSP")
	}
}

func TestConsoleFiltersAndPaging(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"scopes": {OK: true},
		"entries": {
			OK: true, Total: 60,
			Entries: []domain.AdminEntryView{{ID: "e25", Status: "pending", CreatedAt: time.Now()}},
		},
	}}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	target := "/plugins/archive/console?scope=room%40chatroom&status=pending&tag=%E9%A3%8E%E6%99%AF&page=2"
	server.handlePluginConsole(recorder, consoleRequest(http.MethodGet, target), store.AdminSession{Actor: "admin"})

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	call, _ := admin.last("entries")
	if call.Scope != "room@chatroom" || call.Status != "pending" || call.Tag != "风景" {
		t.Fatalf("filters = %+v", call)
	}
	if call.Offset != consolePageSize || call.Limit != consolePageSize {
		t.Fatalf("paging = %+v", call)
	}
	body := recorder.Body.String()
	for _, marker := range []string{"第 2 / 3 页", "下一页", "上一页", "page=2"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("body does not contain %q", marker)
		}
	}
}

func TestConsoleClampsOutOfRangePage(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"scopes":  {OK: true},
		"entries": {OK: true, Total: 5, Entries: []domain.AdminEntryView{{ID: "e1", Status: "approved", CreatedAt: time.Now()}}},
	}}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	server.handlePluginConsole(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console?page=99"), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if len(admin.calls) < 3 {
		t.Fatalf("expected a retry after clamping, calls = %+v", admin.calls)
	}
	last := admin.calls[len(admin.calls)-1]
	if last.Offset != 0 {
		t.Fatalf("clamped offset = %d", last.Offset)
	}
	if !strings.Contains(recorder.Body.String(), "第 1 / 1 页") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func TestConsoleSingleDecisionRedirectsAndAudits(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"approve": {OK: true, Message: "已批准 #e1", Changed: 1},
	}}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	request := consoleFormRequest("/plugins/archive/console/decision", url.Values{
		"action":   {"approve"},
		"entry_id": {"e1"},
		"return":   {"/plugins/archive/console?scope=room&status=pending&page=2"},
		"csrf":     {testCSRF},
	})
	server.handlePluginConsoleDecision(recorder, request, store.AdminSession{Actor: "alice", CSRF: testCSRF})

	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	location := recorder.Header().Get("Location")
	for _, marker := range []string{"scope=room", "status=pending", "page=2", "msg="} {
		if !strings.Contains(location, marker) {
			t.Fatalf("location %q missing %q", location, marker)
		}
	}
	call, _ := admin.last("approve")
	if call.ID != "e1" || call.Actor != "alice" || len(call.IDs) != 0 {
		t.Fatalf("call = %+v", call)
	}
	assertAudit(t, server, "plugin.console.approve", "e1")
}

func TestConsoleBatchDecisionUsesIDs(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"delete": {OK: true, Message: "已删除 2 条记录", Changed: 2},
	}}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	request := consoleFormRequest("/plugins/archive/console/batch", url.Values{
		"action":   {"delete"},
		"entry_id": {"e1", "e2", "e1", " "},
		"return":   {"/plugins/archive/console"},
		"csrf":     {testCSRF},
	})
	server.handlePluginConsoleBatch(recorder, request, store.AdminSession{Actor: "alice"})

	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	call, _ := admin.last("delete")
	if strings.Join(call.IDs, ",") != "e1,e2" || call.ID != "" || call.Actor != "alice" {
		t.Fatalf("call = %+v", call)
	}
	assertAudit(t, server, "plugin.console.batch.delete", "2 条")
}

func TestConsoleTagsUpdate(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"tags": {OK: true, Message: "已更新 #e1 的标签：风景 / 夏天"},
	}}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	request := consoleFormRequest("/plugins/archive/console/tags", url.Values{
		"entry_id": {"e1"},
		"tags":     {"风景  夏天"},
		"return":   {"/plugins/archive/console?tag=风景"},
		"csrf":     {testCSRF},
	})
	server.handlePluginConsoleTags(recorder, request, store.AdminSession{Actor: "alice"})

	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	call, _ := admin.last("tags")
	if call.ID != "e1" || strings.Join(call.Tags, ",") != "风景,夏天" || call.Actor != "alice" {
		t.Fatalf("call = %+v", call)
	}
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "tag=%E9%A3%8E%E6%99%AF") {
		t.Fatalf("location = %q", location)
	}
	assertAudit(t, server, "plugin.console.tags", "e1")
}

func TestConsoleRejectsUnknownAction(t *testing.T) {
	admin := &fakeAdmin{}
	server := newConsoleTestServer(t, admin)
	recorder := httptest.NewRecorder()
	request := consoleFormRequest("/plugins/archive/console/decision", url.Values{
		"action": {"purge"}, "entry_id": {"e1"},
	})
	server.handlePluginConsoleDecision(recorder, request, store.AdminSession{Actor: "alice"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if len(admin.calls) != 0 {
		t.Fatalf("unexpected plugin calls: %+v", admin.calls)
	}
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("location = %q", location)
	}
}

func TestSanitizeConsoleReturn(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: "/plugins/archive/console"},
		{name: "absolute", raw: "https://evil.example/plugins/archive/console", want: "/plugins/archive/console"},
		{name: "other plugin", raw: "/plugins/echo/console", want: "/plugins/archive/console"},
		{name: "other path", raw: "/plugins/archive/settings", want: "/plugins/archive/console"},
		{name: "keeps allowed filters", raw: "/plugins/archive/console?scope=room&status=pending&tag=%E9%A3%8E%E6%99%AF&page=3&evil=1",
			want: "/plugins/archive/console?page=3&scope=room&status=pending&tag=%E9%A3%8E%E6%99%AF"},
		{name: "drops bad status", raw: "/plugins/archive/console?status=rejected", want: "/plugins/archive/console"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeConsoleReturn("archive", tc.raw); got != tc.want {
				t.Fatalf("sanitizeConsoleReturn(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

const archiveConsoleManifest = `{"id":"archive","name":"史官插件","version":"1.2.0","capabilities":["relaybot.plugin.admin.v1"],"console":{"mode":"html","title":"史官工作台"}}`

func TestConsoleFrameRendersSandboxedIframe(t *testing.T) {
	server := newConsoleTestServerWithManifest(t, &fakeAdmin{}, archiveConsoleManifest)
	recorder := httptest.NewRecorder()
	server.handlePluginConsole(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console?scope=room%40chatroom"), store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	for _, marker := range []string{
		`sandbox="allow-scripts"`, `/plugins/archive/console/ui?scope=room%40chatroom`,
		`name="relaybot-console-rpc"`, `name="relaybot-console-csrf"`, `id="plugin-console-reload"`, "史官工作台",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("frame page does not contain %q", marker)
		}
	}
	if strings.Contains(body, "allow-same-origin") {
		t.Fatal("sandbox must not grant same-origin")
	}
	if strings.Contains(body, "经典视图") || strings.Contains(body, "view=classic") {
		t.Fatal("classic view was removed but is still linked")
	}
}

func TestConsoleLegacyClassicQueryStillRendersWorkbench(t *testing.T) {
	// The classic view was removed; old bookmarks must land on the workbench
	// instead of falling back to the host's generic card console.
	server := newConsoleTestServerWithManifest(t, &fakeAdmin{}, archiveConsoleManifest)
	recorder := httptest.NewRecorder()
	server.handlePluginConsole(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console?view=classic"), store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `sandbox="allow-scripts"`) {
		t.Fatal("legacy classic query must still render the workbench iframe")
	}
	if strings.Contains(body, `form="batch-form"`) {
		t.Fatal("generic card console must not be rendered")
	}
}

func TestConsoleUIRouteInjectsSandboxShell(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"ui": {OK: true, HTML: `<div id="plugin-fragment">史官档案</div>`},
	}}
	server := newConsoleTestServerWithManifest(t, admin, archiveConsoleManifest)
	recorder := httptest.NewRecorder()
	server.handlePluginConsoleUI(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console/ui?scope=room%40chatroom&status=pending"), store.AdminSession{Actor: "alice", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	call, ok := admin.last("ui")
	if !ok {
		t.Fatal("ui action was not called")
	}
	if call.Query != "scope=room%40chatroom&status=pending" || call.Actor != "alice" {
		t.Fatalf("ui request = %+v", call)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `<div id="plugin-fragment">`) || !strings.Contains(body, "relaybotConsole.call") {
		t.Fatal("ui shell did not inject the bridge and fragment")
	}
	csp := recorder.Header().Get("Content-Security-Policy")
	for _, marker := range []string{"sandbox allow-scripts", "default-src 'none'", "img-src http://example.com data:", "frame-ancestors http://example.com", "form-action 'none'"} {
		if !strings.Contains(csp, marker) {
			t.Fatalf("CSP %q missing %q", csp, marker)
		}
	}
	if got := recorder.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
}

func TestConsoleUISignsAssetURLsForSandboxedIframe(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"ui": {OK: true, HTML: `<img src="/plugins/archive/console/asset?path=blobs%2Fe1.bin">`},
	}}
	server := newConsoleTestServerWithManifest(t, admin, archiveConsoleManifest)
	writePluginAsset(t, server, "blobs/e1.bin", testPNG(t))

	recorder := httptest.NewRecorder()
	server.handlePluginConsoleUI(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console/ui"), store.AdminSession{Actor: "alice"})
	match := regexp.MustCompile(`/plugins/archive/console/asset\?path=blobs%2Fe1\.bin&amp;exp=[0-9]+&amp;sig=[0-9a-f]+`).FindString(recorder.Body.String())
	if match == "" {
		t.Fatalf("signed asset URL missing: %s", recorder.Body.String())
	}

	target := strings.ReplaceAll(match, "&amp;", "&")
	asset := httptest.NewRequest(http.MethodGet, target, nil)
	asset.SetPathValue("id", "archive")
	assetRecorder := httptest.NewRecorder()
	server.authAsset(server.handlePluginConsoleAsset)(assetRecorder, asset)
	if assetRecorder.Code != http.StatusOK {
		t.Fatalf("signed asset status = %d", assetRecorder.Code)
	}
	if contentType := assetRecorder.Header().Get("Content-Type"); !strings.HasPrefix(contentType, "image/") {
		t.Fatalf("signed asset content type = %q", contentType)
	}
}

func TestConsoleAssetRejectsUnsignedAndTamperedURLs(t *testing.T) {
	server := newConsoleTestServerWithManifest(t, &fakeAdmin{}, archiveConsoleManifest)
	writePluginAsset(t, server, "blobs/e1.bin", testPNG(t))
	writePluginAsset(t, server, "blobs/e2.bin", testPNG(t))
	expires := time.Now().Add(time.Minute).Unix()
	signature := server.assetSignature("archive", "blobs/e1.bin", expires)

	cases := map[string]string{
		"unsigned": "/plugins/archive/console/asset?path=blobs%2Fe1.bin",
		"expired":  "/plugins/archive/console/asset?path=blobs%2Fe1.bin&exp=1&sig=" + signature,
		"tampered": fmt.Sprintf("/plugins/archive/console/asset?path=blobs%%2Fe2.bin&exp=%d&sig=%s", expires, signature),
	}
	for name, target := range cases {
		t.Run(name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.SetPathValue("id", "archive")
			recorder := httptest.NewRecorder()
			server.authAsset(server.handlePluginConsoleAsset)(recorder, request)
			if recorder.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d", recorder.Code)
			}
		})
	}
}

func TestConsoleUIReportsEmptyFragment(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{"ui": {OK: true}}}
	server := newConsoleTestServerWithManifest(t, admin, archiveConsoleManifest)
	recorder := httptest.NewRecorder()
	server.handlePluginConsoleUI(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console/ui"), store.AdminSession{Actor: "alice"})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "插件没有返回工作台内容") {
		t.Fatalf("body = %s", recorder.Body.String())
	}
}

func consoleRPCPost(t *testing.T, body, csrf string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/plugins/archive/console/rpc", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		request.Header.Set("X-CSRF-Token", csrf)
	}
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	request.SetPathValue("id", "archive")
	return request
}

func TestConsoleRPCApprovesAndForcesActor(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"approve": {OK: true, Changed: 1, Message: "已批准 #e1"},
	}}
	server := newConsoleTestServerWithManifest(t, admin, archiveConsoleManifest)
	recorder := httptest.NewRecorder()
	handler := server.authJSON(server.handlePluginConsoleRPC)
	handler(recorder, consoleRPCPost(t, `{"action":"approve","id":"e1","actor":"evil"}`, testCSRF))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var payload struct {
		OK       bool                 `json:"ok"`
		Response domain.AdminResponse `json:"response"`
		Error    string               `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !payload.OK || payload.Response.Changed != 1 || payload.Error != "" {
		t.Fatalf("payload = %+v", payload)
	}
	call, _ := admin.last("approve")
	if call.ID != "e1" || call.Actor != "admin" {
		t.Fatalf("plugin call = %+v", call)
	}
	assertAudit(t, server, "plugin.console.rpc.approve", "e1")
}

func TestConsoleRPCRequiresCSRFHeader(t *testing.T) {
	server := newConsoleTestServerWithManifest(t, &fakeAdmin{}, archiveConsoleManifest)
	recorder := httptest.NewRecorder()
	handler := server.authJSON(server.handlePluginConsoleRPC)
	handler(recorder, consoleRPCPost(t, `{"action":"approve","id":"e1"}`, ""))
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestConsoleRPCRejectsUnknownActionAndFields(t *testing.T) {
	server := newConsoleTestServerWithManifest(t, &fakeAdmin{}, archiveConsoleManifest)
	handler := server.authJSON(server.handlePluginConsoleRPC)
	for _, body := range []string{
		`{"action":"ui"}`,
		`{"action":"approve","id":"e1","bogus":true}`,
		`{"action":"approve","ids":[]}`,
	} {
		recorder := httptest.NewRecorder()
		handler(recorder, consoleRPCPost(t, body, testCSRF))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %s: status = %d", body, recorder.Code)
		}
	}
}

func TestConsoleResolvesNicknames(t *testing.T) {
	admin := &fakeAdmin{results: map[string]domain.AdminResponse{
		"scopes": {OK: true, Scopes: []domain.AdminScope{{ID: "room@chatroom", ChatType: "group"}}},
		"entries": {OK: true, Total: 1, Entries: []domain.AdminEntryView{{
			ID: "e1", Scope: "room@chatroom", ChatType: "group", Status: "approved",
			SenderID: "wxid_sender", CreatedAt: time.Now(),
		}}},
	}}
	server := newConsoleTestServerWithManifest(t, admin, "")
	ctx := context.Background()
	if err := server.store.UpsertContactDetails(ctx, "room@chatroom", "测试群", "group", ""); err != nil {
		t.Fatal(err)
	}
	if err := server.store.UpsertContactDetails(ctx, "wxid_sender", "张三", "", ""); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.handlePluginConsole(recorder, consoleRequest(http.MethodGet, "/plugins/archive/console"), store.AdminSession{Actor: "admin"})
	body := recorder.Body.String()
	for _, marker := range []string{"测试群", "张三"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("console does not show nickname %q", marker)
		}
	}
	if strings.Contains(body, "wxid_sender") {
		t.Fatal("console leaked a resolvable sender ID")
	}
}

func assertAudit(t *testing.T, server *Server, action, detail string) {
	t.Helper()
	events, err := server.store.ListAudit(context.Background(), 10)
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	for _, event := range events {
		if event.Action == action && event.Detail == detail {
			return
		}
	}
	t.Fatalf("audit %q/%q not found: %+v", action, detail, events)
}
