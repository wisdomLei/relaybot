package adapterruntime

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
	"github.com/wisdomLei/relaybot/internal/store"
)

type runnerStub struct {
	mu     sync.Mutex
	starts []pluginrunner.StartRequest
	stops  []string
}

func (s *runnerStub) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/plugins/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		var request pluginrunner.StartRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		s.mu.Lock()
		s.starts = append(s.starts, request)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(pluginrunner.Status{PluginID: request.PluginID, Running: true, PID: 42})
	})
	mux.HandleFunc("POST /v1/plugins/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.stops = append(s.stops, r.PathValue("id"))
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(pluginrunner.Status{PluginID: r.PathValue("id")})
	})
	mux.HandleFunc("GET /v1/plugins/{id}/status", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pluginrunner.Status{PluginID: r.PathValue("id")})
	})
	mux.HandleFunc("GET /v1/plugins/{id}/logs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("adapter line\n"))
	})
	return mux
}

func (s *runnerStub) started() []pluginrunner.StartRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]pluginrunner.StartRequest(nil), s.starts...)
}

func (s *runnerStub) stopped() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.stops...)
}

type fakeSession struct {
	mu             sync.Mutex
	id             string
	shutdown       int
	closed         bool
	ignoreShutdown bool
}

func (s *fakeSession) ExtensionID() string { return s.id }

func (s *fakeSession) SessionID() string { return "session-" + s.id }

func (s *fakeSession) Kind() protocol.Kind { return protocol.KindAdapter }

func (s *fakeSession) PluginManifest() protocol.Manifest {
	return protocol.Manifest{Protocol: protocol.Version, Kind: protocol.KindAdapter, ID: s.id, Version: "1.0.0"}
}

func (s *fakeSession) Invoke(context.Context, protocol.Invocation) (protocol.InvocationResult, error) {
	return protocol.InvocationResult{}, nil
}

func (s *fakeSession) RunTool(context.Context, string, json.RawMessage) (protocol.ToolResult, error) {
	return protocol.ToolResult{}, nil
}

func (s *fakeSession) PushConfig(context.Context, json.RawMessage) error { return nil }

func (s *fakeSession) Shutdown(context.Context, string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shutdown++
	if !s.ignoreShutdown {
		s.closed = true
	}
	return nil
}

func (s *fakeSession) online() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed
}

func adapterDocument(id, version string, autostart bool) string {
	manifest := map[string]any{
		"protocol": "relaybot.ext/v1", "kind": "adapter",
		"id": id, "version": version,
		"channels": []map[string]any{{"id": id + ":default", "name": "Demo"}},
		"capabilities": map[string]any{
			"send": map[string]any{}, "receive": map[string]any{},
			"session": map[string]any{}, "manage": map[string]any{},
		},
	}
	raw, _ := json.Marshal(manifest)
	document := map[string]any{
		"protocol": "relaybot.pkg/v1", "type": "adapter",
		"id": id, "version": version, "displayName": "Demo " + id,
		"entry": "bin/" + id + "-adapter.exe", "args": []string{"--demo"},
		"env": map[string]string{"ADAPTER_FOO": "bar"}, "autostart": autostart,
		"platform": map[string]string{"os": runtime.GOOS, "arch": runtime.GOARCH},
		"manifest": json.RawMessage(raw),
		"private":  []string{"private/core.exe"},
	}
	encoded, _ := json.Marshal(document)
	return string(encoded)
}

func writeAdapterPackage(t *testing.T, dir, id, version string, autostart bool) string {
	t.Helper()
	path := filepath.Join(dir, id+"-"+version+".zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range map[string]string{
		"adapter.json":               adapterDocument(id, version, autostart),
		"bin/" + id + "-adapter.exe": "binary",
		"private/core.exe":           "core",
		"assets/a.txt":               "hello",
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

func newRuntime(t *testing.T, stub *runnerStub) (*Runtime, *store.Store, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	server := httptest.NewServer(stub.handler())
	t.Cleanup(server.Close)
	packages := filepath.Join(dir, "packages", "adapters")
	dataDir := filepath.Join(dir, "adapters")
	tokenFile := filepath.Join(dir, "secrets", "extension.token")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt := New(st, logger)
	rt.SetInstaller(packages, dataDir, pluginrunner.NewClient(server.URL, "runner-token"), "http://127.0.0.1:8090")
	rt.SetHostRuntime("127.0.0.1:8090", tokenFile)
	return rt, st, packages, dataDir, tokenFile
}

func TestInstallStartStopRestartAdapter(t *testing.T) {
	stub := &runnerStub{}
	rt, st, packages, dataDir, tokenFile := newRuntime(t, stub)
	zipPath := writeAdapterPackage(t, t.TempDir(), "demo", "1.2.0", false)
	item, err := rt.InstallPackage(context.Background(), zipPath)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if item.AdapterID != "demo" || item.Version != "1.2.0" ||
		item.PlatformOS != runtime.GOOS || item.PlatformArch != runtime.GOARCH {
		t.Fatalf("installation = %+v", item)
	}
	if !strings.HasPrefix(item.Entry, filepath.Join(packages, "demo", "1.2.0")) {
		t.Fatalf("entry = %q", item.Entry)
	}
	loaded, found, err := st.AdapterInstallation(context.Background(), "demo")
	if err != nil || !found {
		t.Fatalf("store load: found=%v err=%v", found, err)
	}
	if loaded.PackageHash == "" || loaded.ExecutableHash == "" {
		t.Fatalf("hashes = %+v", loaded)
	}

	if err := rt.StartInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("start: %v", err)
	}
	starts := stub.started()
	if len(starts) != 1 {
		t.Fatalf("start calls = %d", len(starts))
	}
	start := starts[0]
	if start.PluginID != "adapter-demo" {
		t.Fatalf("runner key = %q", start.PluginID)
	}
	packageDir := filepath.Join(packages, "demo", "1.2.0")
	if start.WorkDir != packageDir {
		t.Fatalf("workdir = %q, want %q", start.WorkDir, packageDir)
	}
	if filepath.Dir(item.Entry) != filepath.Join(packageDir, "bin") {
		t.Fatalf("entry = %q, want a bin/ entry under %q", item.Entry, packageDir)
	}
	wantEnv := map[string]string{
		"RELAYBOT_EXT_URL":             "127.0.0.1:8090",
		"RELAYBOT_EXT_TOKEN_FILE":      tokenFile,
		"RELAYBOT_DATA_DIR":            filepath.Join(dataDir, "demo"),
		"RELAYBOT_ADAPTER_ID":          "demo",
		"RELAYBOT_ADAPTER_PACKAGE_DIR": packageDir,
		"RELAYBOT_ADAPTER_DATA_DIR":    filepath.Join(dataDir, "demo"),
		"RELAYBOT_HOST_URL":            "http://127.0.0.1:8090",
		"ADAPTER_FOO":                  "bar",
	}
	for name, want := range wantEnv {
		if start.Env[name] != want {
			t.Fatalf("%s = %q, want %q (env %+v)", name, start.Env[name], want, start.Env)
		}
	}
	if start.Env["RELAYBOT_ADAPTER_PACKAGE_DIR"] != packageDir {
		t.Fatalf("package dir env = %q, want %q", start.Env["RELAYBOT_ADAPTER_PACKAGE_DIR"], packageDir)
	}
	if _, exists := start.Env["RELAYBOT_EXT_TOKEN"]; exists {
		t.Fatal("token value was passed through the environment")
	}
	if info, err := os.Stat(filepath.Join(dataDir, "demo")); err != nil || !info.IsDir() {
		t.Fatalf("adapter data directory was not created: %v", err)
	}

	if err := rt.StopInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := stub.stopped(); len(got) != 1 || got[0] != "adapter-demo" {
		t.Fatalf("stop calls = %+v", got)
	}
	if err := rt.RestartInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if got := len(stub.started()); got != 2 {
		t.Fatalf("restart start calls = %d", got)
	}
}

func TestStopPrefersGracefulSessionExit(t *testing.T) {
	stub := &runnerStub{}
	rt, _, _, _, _ := newRuntime(t, stub)
	zipPath := writeAdapterPackage(t, t.TempDir(), "demo", "1.2.0", false)
	if _, err := rt.InstallPackage(context.Background(), zipPath); err != nil {
		t.Fatal(err)
	}
	session := &fakeSession{id: "demo"}
	rt.SetSessionLookup(func(id string) (extserver.PluginSession, bool) {
		if id == session.id && session.online() {
			return session, true
		}
		return nil, false
	})
	if err := rt.StopInstalled(context.Background(), "demo"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if session.shutdown != 1 {
		t.Fatalf("shutdown calls = %d", session.shutdown)
	}
	stops := stub.stopped()
	if len(stops) != 1 || stops[0] != "adapter-demo" {
		t.Fatalf("runner stops = %+v", stops)
	}
}

func TestStopWithoutRunnerReportsStillOnline(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	rt := New(st, logger)
	rt.SetInstaller(filepath.Join(dir, "packages"), filepath.Join(dir, "adapters"), nil, "")
	session := &fakeSession{id: "demo", ignoreShutdown: true}
	rt.SetSessionLookup(func(id string) (extserver.PluginSession, bool) {
		if id == session.id {
			return session, true
		}
		return nil, false
	})
	rt.shutdownWait = 50 * time.Millisecond
	if err := rt.StopInstalled(context.Background(), "demo"); err == nil {
		t.Fatal("stop reported success while the adapter stayed online without a runner")
	}
}

func TestStartAutostartOnlyLaunchesFlaggedAdapters(t *testing.T) {
	stub := &runnerStub{}
	rt, _, _, _, _ := newRuntime(t, stub)
	dir := t.TempDir()
	for _, item := range []struct {
		id        string
		autostart bool
	}{
		{"auto", true}, {"manual", false},
	} {
		zipPath := writeAdapterPackage(t, dir, item.id, "1.0.0", item.autostart)
		if _, err := rt.InstallPackage(context.Background(), zipPath); err != nil {
			t.Fatalf("install %s: %v", item.id, err)
		}
	}
	rt.StartAutostart(context.Background())
	starts := stub.started()
	if len(starts) != 1 || starts[0].PluginID != "adapter-auto" {
		t.Fatalf("autostart calls = %+v", starts)
	}
}

func TestUninstallDispositions(t *testing.T) {
	for _, disposition := range []string{UninstallKeep, UninstallArchive, UninstallDelete} {
		t.Run(disposition, func(t *testing.T) {
			stub := &runnerStub{}
			rt, st, packages, dataDir, _ := newRuntime(t, stub)
			zipPath := writeAdapterPackage(t, t.TempDir(), "demo", "1.2.0", false)
			if _, err := rt.InstallPackage(context.Background(), zipPath); err != nil {
				t.Fatal(err)
			}
			adapterData := filepath.Join(dataDir, "demo")
			if err := os.MkdirAll(adapterData, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(adapterData, "state.txt"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := rt.UninstallAdapter(context.Background(), "demo", disposition); err != nil {
				t.Fatalf("uninstall: %v", err)
			}
			if _, err := os.Stat(filepath.Join(packages, "demo")); !os.IsNotExist(err) {
				t.Fatalf("package directory still exists: %v", err)
			}
			if _, found, err := st.AdapterInstallation(context.Background(), "demo"); err != nil || found {
				t.Fatalf("installation row: found=%v err=%v", found, err)
			}
			_, statErr := os.Stat(adapterData)
			switch disposition {
			case UninstallKeep:
				if statErr != nil {
					t.Fatalf("kept data is missing: %v", statErr)
				}
			case UninstallDelete:
				if !os.IsNotExist(statErr) {
					t.Fatalf("deleted data still exists: %v", statErr)
				}
			case UninstallArchive:
				if !os.IsNotExist(statErr) {
					t.Fatalf("archived source still exists: %v", statErr)
				}
				archives, err := filepath.Glob(filepath.Join(filepath.Dir(dataDir), "adapter-archive", "demo-*"))
				if err != nil || len(archives) != 1 {
					t.Fatalf("archive dirs = %v, err %v", archives, err)
				}
				if _, err := os.Stat(filepath.Join(archives[0], "state.txt")); err != nil {
					t.Fatalf("archived data missing: %v", err)
				}
			}
			if stops := stub.stopped(); len(stops) != 1 || stops[0] != "adapter-demo" {
				t.Fatalf("runner stops = %+v", stops)
			}
		})
	}
}

func TestUninstallAbortsWhenSessionStaysOnline(t *testing.T) {
	stub := &runnerStub{}
	rt, st, packages, dataDir, _ := newRuntime(t, stub)
	zipPath := writeAdapterPackage(t, t.TempDir(), "demo", "1.2.0", false)
	if _, err := rt.InstallPackage(context.Background(), zipPath); err != nil {
		t.Fatal(err)
	}
	session := &fakeSession{id: "demo", ignoreShutdown: true}
	rt.SetSessionLookup(func(id string) (extserver.PluginSession, bool) {
		if id == session.id {
			return session, true
		}
		return nil, false
	})
	rt.shutdownWait = 50 * time.Millisecond
	err := rt.UninstallAdapter(context.Background(), "demo", UninstallDelete)
	if err == nil {
		t.Fatal("uninstall proceeded while the adapter session stayed online")
	}
	if _, err := os.Stat(filepath.Join(packages, "demo")); err != nil {
		t.Fatalf("package was removed despite aborted uninstall: %v", err)
	}
	if _, found, err := st.AdapterInstallation(context.Background(), "demo"); err != nil || !found {
		t.Fatalf("installation row was removed: found=%v err=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "demo")); !os.IsNotExist(err) {
		t.Fatalf("data directory changed despite aborted uninstall: %v", err)
	}
}

func TestRunnerKeyValidation(t *testing.T) {
	if key, err := adapterRunnerKey("demo"); err != nil || key != "adapter-demo" {
		t.Fatalf("key = %q, err %v", key, err)
	}
	for _, id := range []string{"", "Demo", "../x", strings.Repeat("a", 65)} {
		if _, err := adapterRunnerKey(id); err == nil {
			t.Fatalf("id %q was accepted", id)
		}
	}
}
