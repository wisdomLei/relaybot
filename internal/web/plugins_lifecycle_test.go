package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/internal/store"
)

func TestUninstallFindsOfflineInstalledPlugin(t *testing.T) {
	server := newTestServer(t)
	if err := server.store.SavePluginInstallation(context.Background(), store.PluginInstallation{
		PluginID: "demo", Version: "1.0.0", DisplayName: "演示", Entry: "bin/demo.exe",
	}); err != nil {
		t.Fatal(err)
	}
	type call struct{ id, disposition string }
	calls := make([]call, 0, 2)
	server.SetPluginUninstaller(func(_ context.Context, id, disposition string) error {
		calls = append(calls, call{id: id, disposition: disposition})
		return nil
	})

	postForm(t, server, "/plugins/demo/uninstall", "csrf=csrf&data=delete&confirm=demo")
	if len(calls) != 1 || calls[0].id != "demo" || calls[0].disposition != "delete" {
		t.Fatalf("uninstall calls = %+v", calls)
	}

	// A delete without the matching confirmation must not call the uninstaller.
	postForm(t, server, "/plugins/demo/uninstall", "csrf=csrf&data=delete&confirm=other")
	if len(calls) != 1 {
		t.Fatalf("mismatched confirmation uninstalled: %+v", calls)
	}

	// An id with neither a scope row nor an install record is rejected.
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, formInstallRequest("/plugins/ghost/uninstall", "csrf=csrf&data=keep"))
	if len(calls) != 1 {
		t.Fatalf("unknown plugin uninstalled: %+v", calls)
	}
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("unknown plugin did not report an error: %q", location)
	}
}

func TestUninstallKeepsScopeOnlyPlugin(t *testing.T) {
	server := newTestServer(t)
	if err := server.store.EnsurePluginAccess(context.Background(), "reader", "blacklist", "scoped", "scoped"); err != nil {
		t.Fatal(err)
	}
	called := false
	server.SetPluginUninstaller(func(context.Context, string, string) error {
		called = true
		return nil
	})
	postForm(t, server, "/plugins/reader/uninstall", "csrf=csrf&data=keep")
	if !called {
		t.Fatal("uninstaller was not called for a plugin with host rows")
	}
}

func TestUninstallRequiresConfiguredUninstaller(t *testing.T) {
	server := newTestServer(t)
	if err := server.store.SavePluginInstallation(context.Background(), store.PluginInstallation{
		PluginID: "demo", Version: "1.0.0", Entry: "bin/demo.exe",
	}); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, formInstallRequest("/plugins/demo/uninstall", "csrf=csrf&data=keep"))
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("missing uninstaller did not report an error: %q", location)
	}
}
