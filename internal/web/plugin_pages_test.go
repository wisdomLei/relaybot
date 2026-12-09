package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func seedPluginPage(t *testing.T, server *Server, available bool) {
	t.Helper()
	ctx := context.Background()
	if err := server.store.ReplacePluginPages(ctx, "archive", "1.0.0", []protocol.PageDescriptor{
		{ID: "board", Title: "归档看板", URL: "http://127.0.0.1:18601/board?tab=recent"},
	}); err != nil {
		t.Fatal(err)
	}
	if !available {
		if err := server.store.SetPluginPagesAvailable(ctx, "archive", false); err != nil {
			t.Fatal(err)
		}
	}
}

func onlineArchive(server *Server) {
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "archive", DisplayName: "归档", AccessMode: "blacklist"}}
	})
}

func TestPluginsCardShowsPages(t *testing.T) {
	server := newTestServer(t)
	onlineArchive(server)
	seedPluginPage(t, server, true)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		"归档看板", "http://127.0.0.1:18601/board?tab=recent",
		`href="/plugins/archive/p/board"`, `target="_blank"`, `rel="noopener noreferrer"`, "打开",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("plugins page missing %q", want)
		}
	}
}

func TestPluginsCardGreysUnavailablePage(t *testing.T) {
	server := newTestServer(t)
	onlineArchive(server)
	seedPluginPage(t, server, false)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins"))
	body := recorder.Body.String()
	if !strings.Contains(body, "归档看板") || !strings.Contains(body, "不可用") {
		t.Fatalf("unavailable page not rendered greyed: %s", body)
	}
	if strings.Contains(body, `href="/plugins/archive/p/board"`) {
		t.Fatal("unavailable page still rendered a link")
	}
}

func TestPluginPageOpenRedirectsAndAudits(t *testing.T) {
	server := newTestServer(t)
	onlineArchive(server)
	seedPluginPage(t, server, true)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins/archive/p/board"))
	if recorder.Code != http.StatusFound {
		t.Fatalf("status = %d", recorder.Code)
	}
	if got := recorder.Header().Get("Location"); got != "http://127.0.0.1:18601/board?tab=recent" {
		t.Fatalf("location = %q", got)
	}
	events, err := server.store.ListAudit(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Action == "plugin.page.open" && event.Subject == "archive" && event.Actor == "admin" &&
			strings.Contains(event.Detail, "board") {
			found = true
		}
	}
	if !found {
		t.Fatalf("plugin.page.open audit missing: %+v", events)
	}
}

func TestPluginPageOpenUnavailableRedirectsToPlugins(t *testing.T) {
	server := newTestServer(t)
	onlineArchive(server)
	seedPluginPage(t, server, false)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins/archive/p/board"))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if got := recorder.Header().Get("Location"); !strings.HasPrefix(got, "/plugins?err=") {
		t.Fatalf("location = %q", got)
	}
	events, _ := server.store.ListAudit(context.Background(), 20)
	for _, event := range events {
		if event.Action == "plugin.page.open" {
			t.Fatal("an unavailable page was audited as opened")
		}
	}
}

func TestPluginPageOpenUnknownPage(t *testing.T) {
	server := newTestServer(t)
	onlineArchive(server)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/plugins/archive/p/missing"))
	if recorder.Code != http.StatusSeeOther ||
		!strings.HasPrefix(recorder.Header().Get("Location"), "/plugins?err=") {
		t.Fatalf("status = %d location = %q", recorder.Code, recorder.Header().Get("Location"))
	}
}

func TestPluginPageOpenRequiresLogin(t *testing.T) {
	server := newTestServer(t)
	onlineArchive(server)
	seedPluginPage(t, server, true)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/plugins/archive/p/board", nil))
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != "/login" {
		t.Fatalf("status = %d location = %q", recorder.Code, recorder.Header().Get("Location"))
	}
}
