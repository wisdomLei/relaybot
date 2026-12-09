package ctl

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const testControlToken = "test-control-token"

type fakeHost struct {
	mu            sync.Mutex
	tails         []int
	authHeaders   []string
	clientHeaders []string
	version       string
}

func (f *fakeHost) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.authHeaders = append(f.authHeaders, r.Header.Get("Authorization"))
		f.clientHeaders = append(f.clientHeaders, r.Header.Get("X-RelayBot-Ctl-Client"))
		version := f.version
		f.mu.Unlock()

		if r.Header.Get("Authorization") != "Bearer "+testControlToken {
			writeTestError(w, http.StatusUnauthorized, "unauthorized", "missing or invalid control token")
			return
		}
		if version == "" {
			version = "1"
		}
		path := strings.TrimPrefix(r.URL.Path, "/ctl/v1")
		switch {
		case path == "/ping":
			writeTestJSON(w, http.StatusOK, map[string]any{
				"version": version, "pid": 4242, "listen": "127.0.0.1:1",
				"startedAt": "2026-12-09T00:00:00Z", "panelVersion": "0.1.0",
			})
		case path == "/plugins" && r.Method == http.MethodGet:
			writeTestJSON(w, http.StatusOK, map[string]any{
				"runnerConfigured": true,
				"plugins":          []any{testPluginObject(true)},
			})
		case strings.HasPrefix(path, "/plugins/"):
			f.pluginRoute(w, r, strings.TrimPrefix(path, "/plugins/"))
		default:
			http.NotFound(w, r)
		}
	})
}

func (f *fakeHost) pluginRoute(w http.ResponseWriter, r *http.Request, rest string) {
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id != "demo" {
		writeTestError(w, http.StatusNotFound, "not_found", "plugin is not installed")
		return
	}
	switch {
	case len(parts) == 1 && r.Method == http.MethodGet:
		writeTestJSON(w, http.StatusOK, testPluginObject(true))
	case len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "start":
		writeTestJSON(w, http.StatusOK, testPluginObject(true))
	case len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "stop":
		writeTestJSON(w, http.StatusOK, testPluginObject(false))
	case len(parts) == 2 && r.Method == http.MethodPost && parts[1] == "restart":
		writeTestJSON(w, http.StatusOK, testPluginObject(true))
	case len(parts) == 2 && r.Method == http.MethodGet && parts[1] == "logs":
		tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
		f.mu.Lock()
		f.tails = append(f.tails, tail)
		f.mu.Unlock()
		writeTestJSON(w, http.StatusOK, map[string]any{
			"pluginId": id, "tail": tail, "log": "alpha\nbeta\n",
		})
	default:
		http.NotFound(w, r)
	}
}

func testPluginObject(running bool) map[string]any {
	plugin := map[string]any{
		"pluginId": "demo", "displayName": "示例", "version": "1.0.0",
		"runtime": "", "autostart": false, "installedAt": "2026-12-01T10:00:00Z",
		"entry": "demo.exe", "executableHash": "exec", "packageHash": "pkg",
		"registered": running, "running": running, "pid": 0,
		"startedAt": "0001-01-01T00:00:00Z", "exitCode": nil,
		"exitedAt": "0001-01-01T00:00:00Z",
	}
	if running {
		plugin["pid"] = 1234
	}
	return plugin
}

func writeTestJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeTestError(w http.ResponseWriter, status int, code, message string) {
	writeTestJSON(w, status, map[string]any{"error": map[string]any{"code": code, "message": message}})
}

type testHostEnv struct {
	root       string
	dataDir    string
	configPath string
	fake       *fakeHost
	server     *httptest.Server
}

func newTestHostEnv(t *testing.T) *testHostEnv {
	t.Helper()
	// Keep the developer's environment from leaking into config.LoadWith.
	t.Setenv("RELAYBOT_DATA_DIR", "")
	t.Setenv("RELAYBOT_LISTEN", "")
	t.Setenv("RELAYBOT_CONFIG", "")

	fake := &fakeHost{}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)

	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRuntimeFile(t, dataDir, server.Listener.Addr().String())
	writeTokenFile(t, dataDir, testControlToken)
	configPath := writeConfigFile(t, root, "data")

	return &testHostEnv{
		root: root, dataDir: dataDir, configPath: configPath,
		fake: fake, server: server,
	}
}

func writeRuntimeFile(t *testing.T, dataDir, listen string) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"pid": 4242, "listen": listen, "started_at": "2026-12-09T00:00:00Z", "setup_required": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "runtime.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeTokenFile(t *testing.T, dataDir, token string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "secrets", "ctl.token"), []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeConfigFile(t *testing.T, root, dataDir string) string {
	t.Helper()
	path := filepath.Join(root, "relaybot.json")
	body := `{"data_dir":` + strconv.Quote(dataDir) + `,"log_dir":"logs"}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runCtl(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRunListSummary(t *testing.T) {
	env := newTestHostEnv(t)
	code, stdout, stderr := runCtl(t, "--config", env.configPath, "plugin", "list")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	for _, want := range []string{"demo", "1.0.0", "running pid=1234", "demo.exe"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("summary %q missing %q", stdout, want)
		}
	}
}

func TestRunJSONCanFollowSubcommand(t *testing.T) {
	env := newTestHostEnv(t)
	code, stdout, stderr := runCtl(t, "--config", env.configPath, "plugin", "list", "--json")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	var payload struct {
		RunnerConfigured bool `json:"runnerConfigured"`
		Plugins          []struct {
			PluginID string `json:"pluginId"`
			Entry    string `json:"entry"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal([]byte(stdout), &payload); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, stdout)
	}
	if !payload.RunnerConfigured || len(payload.Plugins) != 1 || payload.Plugins[0].PluginID != "demo" {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	if payload.Plugins[0].Entry != "demo.exe" {
		t.Fatalf("entry = %q", payload.Plugins[0].Entry)
	}
}

func TestRunStatusAndLogsSummary(t *testing.T) {
	env := newTestHostEnv(t)

	code, stdout, stderr := runCtl(t, "plugin", "status", "demo", "--config", env.configPath)
	if code != exitOK {
		t.Fatalf("status exit = %d, stderr = %s", code, stderr)
	}
	if !strings.Contains(stdout, "demo") || !strings.Contains(stdout, "running pid=1234") {
		t.Fatalf("status summary = %q", stdout)
	}

	code, stdout, stderr = runCtl(t, "--config", env.configPath, "plugin", "logs", "demo")
	if code != exitOK {
		t.Fatalf("logs exit = %d, stderr = %s", code, stderr)
	}
	if stdout != "alpha\nbeta\n" {
		t.Fatalf("logs output = %q", stdout)
	}
}

func TestRunClampsLogTail(t *testing.T) {
	env := newTestHostEnv(t)
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"plugin", "logs", "demo"}, 200},
		{[]string{"plugin", "logs", "demo", "--tail", "0"}, 1},
		{[]string{"plugin", "logs", "demo", "--tail", "5000"}, 2000},
		{[]string{"plugin", "logs", "demo", "--tail=42"}, 42},
	}
	for _, tc := range cases {
		args := append([]string{"--config", env.configPath}, tc.args...)
		code, _, stderr := runCtl(t, args...)
		if code != exitOK {
			t.Fatalf("args %v exit = %d, stderr = %s", tc.args, code, stderr)
		}
	}
	env.fake.mu.Lock()
	defer env.fake.mu.Unlock()
	if len(env.fake.tails) != len(cases) {
		t.Fatalf("recorded tails = %v", env.fake.tails)
	}
	for index, tc := range cases {
		if env.fake.tails[index] != tc.want {
			t.Fatalf("args %v tail = %d, want %d", tc.args, env.fake.tails[index], tc.want)
		}
	}
}

func TestRunDataDirOverridesConfigAndEnv(t *testing.T) {
	env := newTestHostEnv(t)
	// Point the config at a directory with no runtime.json, then override it.
	brokenConfig := writeConfigFile(t, t.TempDir(), filepath.Join(t.TempDir(), "missing"))
	t.Setenv("RELAYBOT_DATA_DIR", filepath.Join(t.TempDir(), "also-missing"))

	code, _, stderr := runCtl(t, "--config", brokenConfig, "--data-dir", env.dataDir, "plugin", "list")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
}

func TestRunExitCodes(t *testing.T) {
	env := newTestHostEnv(t)

	t.Run("missing runtime", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		if err := os.MkdirAll(filepath.Join(dataDir, "secrets"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeTokenFile(t, dataDir, testControlToken)
		configPath := writeConfigFile(t, root, "data")
		code, _, stderr := runCtl(t, "--config", configPath, "plugin", "list")
		if code != exitHostUnavailable {
			t.Fatalf("exit = %d, stderr = %s", code, stderr)
		}
		if !strings.Contains(stderr, "runtime.json") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("missing token", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		writeRuntimeFile(t, dataDir, env.server.Listener.Addr().String())
		configPath := writeConfigFile(t, root, "data")
		code, _, stderr := runCtl(t, "--config", configPath, "plugin", "list")
		if code != exitAuth {
			t.Fatalf("exit = %d, stderr = %s", code, stderr)
		}
		if !strings.Contains(stderr, "令牌文件缺失") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("unauthorized", func(t *testing.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		writeRuntimeFile(t, dataDir, env.server.Listener.Addr().String())
		writeTokenFile(t, dataDir, "wrong-token")
		configPath := writeConfigFile(t, root, "data")
		code, _, stderr := runCtl(t, "--config", configPath, "plugin", "list")
		if code != exitAuth {
			t.Fatalf("exit = %d, stderr = %s", code, stderr)
		}
	})

	t.Run("not found", func(t *testing.T) {
		code, stdout, stderr := runCtl(t, "--config", env.configPath, "plugin", "status", "missing")
		if code != exitRequest {
			t.Fatalf("exit = %d, stderr = %s", code, stderr)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q", stdout)
		}
		if !strings.Contains(stderr, "not installed") {
			t.Fatalf("stderr = %q", stderr)
		}
	})

	t.Run("connection refused", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		address := server.Listener.Addr().String()
		server.Close()

		root := t.TempDir()
		dataDir := filepath.Join(root, "data")
		writeRuntimeFile(t, dataDir, address)
		writeTokenFile(t, dataDir, testControlToken)
		configPath := writeConfigFile(t, root, "data")
		code, _, stderr := runCtl(t, "--config", configPath, "plugin", "list")
		if code != exitHostUnavailable {
			t.Fatalf("exit = %d, stderr = %s", code, stderr)
		}
	})

	t.Run("version mismatch", func(t *testing.T) {
		env.fake.mu.Lock()
		env.fake.version = "2"
		env.fake.mu.Unlock()
		t.Cleanup(func() {
			env.fake.mu.Lock()
			env.fake.version = ""
			env.fake.mu.Unlock()
		})
		code, _, stderr := runCtl(t, "--config", env.configPath, "plugin", "list")
		if code != exitRequest {
			t.Fatalf("exit = %d, stderr = %s", code, stderr)
		}
	})
}

func TestRunUsageErrors(t *testing.T) {
	env := newTestHostEnv(t)
	cases := [][]string{
		{"--config", env.configPath},
		{"--config", env.configPath, "merge"},
		{"--config", env.configPath, "plugin"},
		{"--config", env.configPath, "plugin", "status"},
		{"--config", env.configPath, "plugin", "list", "extra"},
		{"--config", env.configPath, "plugin", "list", "--bogus"},
		{"--config", env.configPath, "plugin", "logs", "demo", "--tail", "x"},
		{"--config", env.configPath, "plugin", "logs", "demo", "--nope"},
		{"--config"},
	}
	for _, args := range cases {
		code, stdout, stderr := runCtl(t, args...)
		if code != exitUsage {
			t.Fatalf("args %v exit = %d, want %d (stderr %s)", args, code, exitUsage, stderr)
		}
		if stdout != "" {
			t.Fatalf("args %v wrote stdout %q", args, stdout)
		}
		if stderr == "" {
			t.Fatalf("args %v wrote no usage text", args)
		}
	}
}

func TestRunJSONFailureWritesEnvelope(t *testing.T) {
	env := newTestHostEnv(t)
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	writeRuntimeFile(t, dataDir, env.server.Listener.Addr().String())
	writeTokenFile(t, dataDir, "wrong-token")
	configPath := writeConfigFile(t, root, "data")

	code, stdout, stderr := runCtl(t, "--config", configPath, "--json", "plugin", "list")
	if code != exitAuth {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q", stdout)
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(stderr), &envelope); err != nil {
		t.Fatalf("stderr is not an error envelope: %v\n%s", err, stderr)
	}
	if envelope.Error.Code != "unauthorized" || envelope.Error.Message == "" {
		t.Fatalf("unexpected envelope: %+v", envelope)
	}
}

func TestRunSendsClientPID(t *testing.T) {
	env := newTestHostEnv(t)
	code, _, stderr := runCtl(t, "--config", env.configPath, "plugin", "status", "demo")
	if code != exitOK {
		t.Fatalf("exit = %d, stderr = %s", code, stderr)
	}
	env.fake.mu.Lock()
	defer env.fake.mu.Unlock()
	if len(env.fake.clientHeaders) == 0 {
		t.Fatal("no requests recorded")
	}
	want := "pid=" + strconv.Itoa(os.Getpid())
	for _, header := range env.fake.clientHeaders {
		if header != want {
			t.Fatalf("client header = %q, want %q", header, want)
		}
	}
}
