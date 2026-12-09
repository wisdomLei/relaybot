package pluginruntime

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
)

type runnerStub struct {
	mu      sync.Mutex
	started []pluginrunner.StartRequest
	stopped []string
}

func (s *runnerStub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/plugins/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		var request pluginrunner.StartRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		s.mu.Lock()
		s.started = append(s.started, request)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(pluginrunner.Status{PluginID: request.PluginID, Running: true, PID: 123})
	})
	mux.HandleFunc("POST /v1/plugins/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.stopped = append(s.stopped, r.PathValue("id"))
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(pluginrunner.Status{PluginID: r.PathValue("id")})
	})
	mux.HandleFunc("GET /v1/plugins/{id}/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pluginrunner.Status{PluginID: r.PathValue("id")})
	})
	mux.HandleFunc("GET /v1/plugins/{id}/logs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("line\n"))
	})
	return mux
}

func writeTestPackage(t *testing.T, dir string) string {
	t.Helper()
	manifest := map[string]any{
		"protocol": "relaybot.ext/v1", "kind": "plugin",
		"id": "demo", "version": "1.2.0",
		"permissions": []string{"channels.list"},
	}
	rawManifest, _ := json.Marshal(manifest)
	document, _ := json.Marshal(map[string]any{
		"id": "demo", "version": "1.2.0", "displayName": "Demo",
		"entry": "bin/plugin.exe", "manifest": json.RawMessage(rawManifest),
	})
	path := filepath.Join(dir, "demo.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range map[string]string{
		"plugin.json": string(document), "bin/plugin.exe": "binary",
	} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte(content))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInstallStartStopWithRunner(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	stub := &runnerStub{}
	server := httptest.NewServer(stub.handler())
	defer server.Close()
	packages := filepath.Join(t.TempDir(), "packages")
	runtime.SetInstaller(packages, pluginrunner.NewClient(server.URL, "runner-token"),
		"http://127.0.0.1:8090", func(pluginID string, _ time.Duration) (string, error) {
			return "start-token-for-" + pluginID, nil
		})
	if !runtime.RunnerConfigured() {
		t.Fatal("runner should be configured")
	}

	zipPath := writeTestPackage(t, t.TempDir())
	item, err := runtime.InstallPackage(context.Background(), zipPath)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if item.PluginID != "demo" || item.Version != "1.2.0" {
		t.Fatalf("installation = %+v", item)
	}
	installed, err := runtime.ListInstalled(context.Background())
	if err != nil || len(installed) != 1 {
		t.Fatalf("installed = %+v, err %v", installed, err)
	}

	if err := runtime.StartInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("start: %v", err)
	}
	stub.mu.Lock()
	if len(stub.started) != 1 {
		t.Fatalf("start calls = %d", len(stub.started))
	}
	start := stub.started[0]
	stub.mu.Unlock()
	if start.Env["RELAYBOT_BOOTSTRAP_TOKEN"] != "start-token-for-demo" {
		t.Fatalf("token env = %q", start.Env["RELAYBOT_BOOTSTRAP_TOKEN"])
	}
	if start.Env["RELAYBOT_HOST_URL"] != "http://127.0.0.1:8090" ||
		start.Env["RELAYBOT_PLUGIN_ID"] != "demo" {
		t.Fatalf("host env = %+v", start.Env)
	}
	// runtime.data is <temp data dir>/plugins, so this is exactly
	// <data>/plugins/<id> for the temporary data directory under test.
	wantDataDir := filepath.Join(runtime.data, "demo")
	if got := start.Env["RELAYBOT_PLUGIN_DATA_DIR"]; got != wantDataDir {
		t.Fatalf("plugin data dir env = %q, want %q", got, wantDataDir)
	}
	if !strings.HasPrefix(start.Entry, packages) {
		t.Fatalf("entry %q is outside the package root", start.Entry)
	}
	// The runner launches the child with this directory: a bin/<x>.exe entry
	// must still see the package root as its working directory.
	if want := pluginpkg.PackageDir(packages, "demo", "1.2.0"); start.WorkDir != want {
		t.Fatalf("start workdir = %q, want package root %q", start.WorkDir, want)
	}

	if err := runtime.StopInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	stub.mu.Lock()
	stopped := append([]string(nil), stub.stopped...)
	stub.mu.Unlock()
	if len(stopped) != 1 || stopped[0] != "demo" {
		t.Fatalf("stop calls = %+v", stopped)
	}
}

func TestAcceptPluginStartReconcilesInstalledManifest(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	runtime.SetInstaller(filepath.Join(t.TempDir(), "packages"), nil, "", nil)
	zipPath := writeTestPackage(t, t.TempDir())
	if _, err := runtime.InstallPackage(context.Background(), zipPath); err != nil {
		t.Fatalf("install: %v", err)
	}
	approved := protocol.Manifest{
		Protocol: protocol.Version, Kind: protocol.KindPlugin,
		ID: "demo", Version: "1.2.0", Permissions: []string{"channels.list"},
	}
	if err := runtime.AcceptPluginStart(approved); err != nil {
		t.Fatalf("matching manifest rejected: %v", err)
	}

	// Permission and event order is not meaningful.
	withEventsA := approved
	withEventsA.Events = []string{"message.recalled", "message.created"}
	withEventsB := approved
	withEventsB.Events = []string{"message.created", "message.recalled"}
	if mismatch := manifestMismatch(withEventsA, withEventsB); mismatch != "" {
		t.Fatalf("set order produced a mismatch: %s", mismatch)
	}

	// pages: nil and an explicit empty list are the same declaration, but a
	// page that exists on only one side is a real difference.
	withPagesA := approved
	withPagesA.Pages = nil
	withPagesB := approved
	withPagesB.Pages = []protocol.PageDescriptor{}
	if mismatch := manifestMismatch(withPagesA, withPagesB); mismatch != "" {
		t.Fatalf("nil and empty pages produced a mismatch: %s", mismatch)
	}
	withPagesB.Pages = []protocol.PageDescriptor{{ID: "board", Title: "看板"}}
	if mismatch := manifestMismatch(withPagesA, withPagesB); mismatch == "" {
		t.Fatal("a pages difference was not reported")
	}

	for name, change := range map[string]func(*protocol.Manifest){
		"version":     func(m *protocol.Manifest) { m.Version = "1.3.0" },
		"permissions": func(m *protocol.Manifest) { m.Permissions = []string{"channels.list", "message.send"} },
		"tools": func(m *protocol.Manifest) {
			m.Tools = []protocol.ToolDescriptor{{Name: "extra"}}
		},
		"settings": func(m *protocol.Manifest) {
			m.Settings = &protocol.SettingsContribution{Schema: json.RawMessage(`{"type":"object"}`)}
		},
	} {
		manifest := approved
		change(&manifest)
		if err := runtime.AcceptPluginStart(manifest); err == nil {
			t.Fatalf("changed %s manifest was accepted", name)
		}
	}
	events, err := runtime.store.ListAudit(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	rejected := 0
	for _, event := range events {
		if event.Action == "plugin.manifest.reject" && event.Subject == "demo" {
			rejected++
		}
	}
	if rejected != 4 {
		t.Fatalf("manifest reject audit rows = %d, want 4", rejected)
	}
}

func TestStartInstalledRefusesTamperedExecutable(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	stub := &runnerStub{}
	server := httptest.NewServer(stub.handler())
	defer server.Close()
	runtime.SetInstaller(filepath.Join(t.TempDir(), "packages"),
		pluginrunner.NewClient(server.URL, "runner-token"), "http://127.0.0.1:8090", nil)
	zipPath := writeTestPackage(t, t.TempDir())
	item, err := runtime.InstallPackage(context.Background(), zipPath)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := os.WriteFile(item.Entry, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runtime.StartInstalled(context.Background(), "demo"); err == nil {
		t.Fatal("tampered executable was started")
	}
}

func writeScriptTestPackage(t *testing.T, dir string) string {
	t.Helper()
	manifest := map[string]any{
		"protocol": "relaybot.ext/v1", "kind": "plugin",
		"id": "scripted", "version": "2.0.0",
	}
	rawManifest, _ := json.Marshal(manifest)
	document, _ := json.Marshal(map[string]any{
		"id": "scripted", "version": "2.0.0", "displayName": "Scripted",
		"entry": "plugin.js", "runtime": "script", "engine": "js",
		"limits":      map[string]any{"timeoutMs": 2500, "maxResponseBytes": 4096},
		"permissions": map[string]any{"network": []string{"api.example.com"}, "storage": true},
		"manifest":    json.RawMessage(rawManifest),
	})
	path := filepath.Join(dir, "scripted.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range map[string]string{
		"plugin.json": string(document), "plugin.js": "relaybot.onMessage(() => {})",
	} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte(content))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestInstallAndStartScriptPackagePassesRuntimeMetadata(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	stub := &runnerStub{}
	server := httptest.NewServer(stub.handler())
	defer server.Close()
	packages := filepath.Join(t.TempDir(), "packages")
	runtime.SetInstaller(packages, pluginrunner.NewClient(server.URL, "runner-token"),
		"http://127.0.0.1:8090", func(pluginID string, _ time.Duration) (string, error) {
			return "start-token-for-" + pluginID, nil
		})
	zipPath := writeScriptTestPackage(t, t.TempDir())
	item, err := runtime.InstallPackage(context.Background(), zipPath)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if item.Runtime != "script" || item.Engine != "js" {
		t.Fatalf("runtime metadata = %+v", item)
	}
	if item.Limits.TimeoutMs != 2500 || !item.RuntimePermissions.Storage {
		t.Fatalf("limits/permissions = %+v %+v", item.Limits, item.RuntimePermissions)
	}
	if err := runtime.StartInstalled(context.Background(), "scripted"); err != nil {
		t.Fatalf("start: %v", err)
	}
	stub.mu.Lock()
	start := stub.started[0]
	stub.mu.Unlock()
	if start.Runtime != "script" || start.Engine != "js" {
		t.Fatalf("runner start runtime = %+v", start)
	}
	if start.Limits.TimeoutMs != 2500 || !start.Permissions.Storage {
		t.Fatalf("runner start limits/permissions = %+v %+v", start.Limits, start.Permissions)
	}
	if len(start.Manifest) == 0 {
		t.Fatal("runner start has no approved manifest")
	}
	if want := pluginpkg.PackageDir(packages, "scripted", "2.0.0"); start.WorkDir != want {
		t.Fatalf("script start workdir = %q, want package root %q", start.WorkDir, want)
	}
	if err := os.WriteFile(item.Entry, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runtime.StartInstalled(context.Background(), "scripted"); err == nil {
		t.Fatal("tampered script entry was started")
	}
}
