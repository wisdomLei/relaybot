package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"relaybot/internal/domain"
	"relaybot/internal/store"
)

func actionRequest(t *testing.T, target string, values url.Values) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Requested-With", "fetch")
	request.Header.Set("Accept", "application/json")
	return request
}

func decodeAction(t *testing.T, recorder *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode %q: %v", recorder.Body.String(), err)
	}
	return payload
}

func TestPluginReorderWritesSortOrder(t *testing.T) {
	server := newUploadTestServer(t)
	ctx := context.Background()
	for _, id := range []string{"first", "second", "third"} {
		if err := server.store.UpsertPlugin(ctx, domain.Plugin{
			ID: id, Name: id, Version: "1.0.0", CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	request := actionRequest(t, "/plugins/reorder", url.Values{
		"order": {"third,first,second"},
	})
	recorder := httptest.NewRecorder()
	server.handlePluginReorder(recorder, request, store.AdminSession{Actor: "admin"})
	payload := decodeAction(t, recorder)
	if payload["ok"] != true {
		t.Fatalf("reorder payload = %#v", payload)
	}

	plugins, err := server.store.ListPlugins(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(plugins))
	for _, plugin := range plugins {
		got = append(got, plugin.ID)
	}
	want := []string{"third", "first", "second"}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("order = %v, want %v", got, want)
		}
	}
}

func TestPluginReorderRejectsUnknownPlugin(t *testing.T) {
	server := newUploadTestServer(t)
	request := actionRequest(t, "/plugins/reorder", url.Values{"order": {"ghost"}})
	recorder := httptest.NewRecorder()
	server.handlePluginReorder(recorder, request, store.AdminSession{Actor: "admin"})
	if payload := decodeAction(t, recorder); payload["ok"] == true {
		t.Fatalf("unknown plugin must be rejected: %#v", payload)
	}
}

func TestPluginGlobalWritesPermissionWithoutStopping(t *testing.T) {
	server := newUploadTestServer(t)
	ctx := context.Background()
	if err := server.store.UpsertPlugin(ctx, domain.Plugin{
		ID: "demo", Name: "Demo", Version: "1.0.0", Enabled: true, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	request := actionRequest(t, "/plugins/demo/global", url.Values{"enabled": {"0"}})
	request.SetPathValue("id", "demo")
	recorder := httptest.NewRecorder()
	server.handlePluginGlobal(recorder, request, store.AdminSession{Actor: "admin"})
	if payload := decodeAction(t, recorder); payload["ok"] != true {
		t.Fatalf("global payload = %#v", payload)
	}
	policy, found, err := server.store.GetPluginPolicy(ctx, "demo", "")
	if err != nil || !found {
		t.Fatalf("global policy missing: %v", err)
	}
	if policy.Enabled {
		t.Fatalf("policy = %#v", policy)
	}
	record, _, err := server.store.GetPlugin(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if !record.Enabled {
		t.Fatal("turning the permission off must not stop the plugin process")
	}
}
