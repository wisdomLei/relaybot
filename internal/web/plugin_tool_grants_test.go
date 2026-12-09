package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func grantPlugins(server *Server, callerTools ...string) {
	caller := PluginView{ID: "caller", DisplayName: "调用方", AccessMode: "blacklist"}
	for _, name := range callerTools {
		caller.Tools = append(caller.Tools, ToolView{Name: name})
	}
	callee := PluginView{
		ID: "callee", DisplayName: "被调方", AccessMode: "blacklist",
		Tools: []ToolView{{Name: "lookup", Description: "查询"}},
	}
	server.SetPluginSource(func() []PluginView { return []PluginView{caller, callee} })
}

func postGrant(t *testing.T, server *Server, target, body string) *httptest.ResponseRecorder {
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

func TestPluginCardShowsToolGrants(t *testing.T) {
	server := newTestServer(t)
	grantPlugins(server, "lookup")
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins"))
	body := recorder.Body.String()
	for _, want := range []string{
		"允许其他插件调用", "调用方", "caller", "lookup", "授权整个插件",
		`aria-checked="false"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("plugins page missing %q", want)
		}
	}
}

func TestPluginToolGrantToggle(t *testing.T) {
	server := newTestServer(t)
	grantPlugins(server, "lookup")
	ctx := context.Background()

	postGrant(t, server, "/plugins/callee/tool-grants", "csrf=csrf&caller=caller&tool=lookup&granted=1")
	granted, err := server.store.PluginToolGranted(ctx, "caller", "callee", "lookup")
	if err != nil || !granted {
		t.Fatalf("granted=%v err=%v", granted, err)
	}
	events, _ := server.store.ListAudit(ctx, 20)
	found := false
	for _, event := range events {
		if event.Action == "plugin.tool.grant" && event.Subject == "callee" &&
			strings.Contains(event.Detail, "caller.lookup") {
			found = true
		}
	}
	if !found {
		t.Fatalf("grant audit missing: %+v", events)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins"))
	if !strings.Contains(recorder.Body.String(), `aria-checked="true"`) {
		t.Fatal("granted tool is not shown as checked")
	}

	postGrant(t, server, "/plugins/callee/tool-grants", "csrf=csrf&caller=caller&tool=lookup&granted=0")
	granted, _ = server.store.PluginToolGranted(ctx, "caller", "callee", "lookup")
	if granted {
		t.Fatal("revoke did not take effect")
	}
}

func TestWholePluginGrantCoversOnlyCurrentTools(t *testing.T) {
	server := newTestServer(t)
	grantPlugins(server, "lookup", "search")
	ctx := context.Background()

	postGrant(t, server, "/plugins/callee/tool-grants/whole", "csrf=csrf&caller=caller&granted=1")
	for _, tool := range []string{"lookup", "search"} {
		granted, _ := server.store.PluginToolGranted(ctx, "caller", "callee", tool)
		if !granted {
			t.Fatalf("whole grant missed %q", tool)
		}
	}
	// A tool added afterwards is not covered by the earlier whole grant.
	granted, _ := server.store.PluginToolGranted(ctx, "caller", "callee", "later")
	if granted {
		t.Fatal("a tool that did not exist at grant time was granted")
	}

	postGrant(t, server, "/plugins/callee/tool-grants/whole", "csrf=csrf&caller=caller&granted=0")
	if grants, _ := server.store.PluginToolGrants(ctx, "callee"); len(grants) != 0 {
		t.Fatalf("whole revoke left grants: %+v", grants)
	}
}

func TestToolGrantRejectsUnknownCallerTool(t *testing.T) {
	server := newTestServer(t)
	grantPlugins(server, "lookup")
	postGrant(t, server, "/plugins/callee/tool-grants", "csrf=csrf&caller=caller&tool=missing&granted=1")
	granted, _ := server.store.PluginToolGranted(context.Background(), "caller", "callee", "missing")
	if granted {
		t.Fatal("an undeclared tool was granted")
	}
}
