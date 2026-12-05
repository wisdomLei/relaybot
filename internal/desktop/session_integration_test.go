package desktop

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestFakeHostProcess is the stand-in host used by the session integration
// test. It writes runtime.json/setup-token.txt and serves healthz plus the
// internal shutdown endpoint.
func TestFakeHostProcess(t *testing.T) {
	if os.Getenv("RELAYBOT_FAKE_HOST") != "1" {
		return
	}
	fmt.Fprintf(os.Stdout, "fake host starting listen=%s data=%s\n",
		os.Getenv("RELAYBOT_LISTEN"), os.Getenv("RELAYBOT_DATA_DIR"))
	dataDir := os.Getenv("RELAYBOT_DATA_DIR")
	if dataDir == "" {
		os.Exit(2)
	}
	listen := os.Getenv("RELAYBOT_LISTEN")
	if listen == "" || IsAutoListen(listen) {
		listen = "127.0.0.1:0"
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		os.Exit(3)
	}
	actual := listener.Addr().String()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/internal/shutdown", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost ||
			r.Header.Get("X-RelayBot-Shutdown-Token") != os.Getenv("RELAYBOT_SHUTDOWN_TOKEN") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		_ = os.Remove(filepath.Join(dataDir, "runtime.json"))
		w.WriteHeader(http.StatusNoContent)
		go func() {
			time.Sleep(100 * time.Millisecond)
			_ = listener.Close()
			os.Exit(0)
		}()
	})
	server := &http.Server{Handler: mux}
	go func() { _ = server.Serve(listener) }()

	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		os.Exit(4)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "setup-token.txt"),
		[]byte("fake-setup-token\n"), 0o600); err != nil {
		os.Exit(5)
	}
	payload := fmt.Sprintf(
		`{"pid":%d,"listen":%q,"started_at":%q,"setup_required":true}`,
		os.Getpid(), actual, time.Now().UTC().Format(time.RFC3339),
	)
	if err := os.WriteFile(filepath.Join(dataDir, "runtime.json"), []byte(payload), 0o600); err != nil {
		os.Exit(6)
	}
	select {}
}

// TestFakeRunnerProcess blocks until the supervisor terminates it.
func TestFakeRunnerProcess(t *testing.T) {
	if os.Getenv("RELAYBOT_FAKE_RUNNER") != "1" {
		return
	}
	fmt.Fprintf(os.Stdout, "fake runner packages=%s logs=%s listen=%s data=%s\n",
		os.Getenv("RELAYBOT_PACKAGE_ROOT"),
		os.Getenv("RELAYBOT_RUNNER_LOG_DIR"),
		os.Getenv("RELAYBOT_RUNNER_LISTEN"),
		os.Getenv("RELAYBOT_RUNNER_DATA_DIR"))
	select {}
}

func TestSessionStartsChildrenPersistsAutoAndStops(t *testing.T) {
	root := t.TempDir()
	spec := runtimeSpec{
		root: root, executable: os.Args[0],
		hostArgs:     []string{"-test.run=TestFakeHostProcess"},
		runnerArgs:   []string{"-test.run=TestFakeRunnerProcess"},
		startTimeout: 10 * time.Second, shutdownTimeout: 5 * time.Second,
		logger: discardLogger(), noBrowser: true,
	}
	// The child test processes are the same binary; select the fake role via
	// env. ChildSpec.Env is appended to the parent environment.
	t.Setenv("RELAYBOT_FAKE_HOST", "")
	t.Setenv("RELAYBOT_FAKE_RUNNER", "")

	// Inject the role env through the session by wrapping the child specs: the
	// session builds them, so the fake process is selected by the test-run flag
	// plus env set here for both children (harmless for the other role).
	t.Setenv("RELAYBOT_FAKE_HOST", "1")
	t.Setenv("RELAYBOT_FAKE_RUNNER", "1")

	cfg := Config{DataDir: "data", LogDir: "logs", Listen: ListenAuto}
	session := newSession(spec, cfg, discardLogger())
	if err := session.start(context.Background()); err != nil {
		t.Fatalf("session.start: %v", err)
	}
	defer session.stop()

	if IsAutoListen(session.cfg.Listen) {
		t.Fatalf("auto listen address was not persisted: %+v", session.cfg)
	}
	loaded, exists, err := LoadConfig(root)
	if err != nil || !exists {
		t.Fatalf("LoadConfig = %+v, %v, %v", loaded, exists, err)
	}
	if loaded.Listen != session.cfg.Listen {
		t.Fatalf("persisted listen = %q, session listen = %q", loaded.Listen, session.cfg.Listen)
	}
	if !strings.Contains(session.panelURL, "/setup?token=fake-setup-token") {
		t.Fatalf("panel URL = %q", session.panelURL)
	}
	if _, _, err := AttachRuntime(context.Background(), session.layout.DataDir); err != nil {
		t.Fatalf("AttachRuntime: %v", err)
	}

	session.stop()
	if _, err := os.Stat(session.layout.RuntimePath); !os.IsNotExist(err) {
		t.Fatalf("runtime.json still present after stop: %v", err)
	}
	info, err := os.Stat(session.layout.HostLogPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("host log missing or empty: %v", err)
	}
	if info, err := os.Stat(session.layout.RunnerLogPath); err != nil || info.Size() == 0 {
		t.Fatalf("runner log missing or empty: %v", err)
	}
	runnerLog, err := os.ReadFile(session.layout.RunnerLogPath)
	if err != nil {
		t.Fatal(err)
	}
	wantPackageRoot := filepath.Join(session.layout.DataDir, "packages")
	if !strings.Contains(string(runnerLog), "packages="+wantPackageRoot) {
		t.Fatalf("runner did not receive RELAYBOT_PACKAGE_ROOT=%s:\n%s", wantPackageRoot, runnerLog)
	}
	wantRunnerData := filepath.Join(session.layout.DataDir, "plugins")
	if !strings.Contains(string(runnerLog), "data="+wantRunnerData) {
		t.Fatalf("runner did not receive RELAYBOT_RUNNER_DATA_DIR=%s:\n%s", wantRunnerData, runnerLog)
	}
	if _, err := os.Stat(wantRunnerData); err != nil {
		t.Fatalf("runner data directory was not created: %v", err)
	}
}
