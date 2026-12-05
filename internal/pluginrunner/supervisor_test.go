package pluginrunner

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relaybot/internal/pluginpkg"
)

type fakeScript struct {
	mu       sync.Mutex
	started  int
	closed   int
	runCtx   context.Context
	runDone  chan struct{}
	runEnded chan struct{}
}

func (f *fakeScript) Run(ctx context.Context) error {
	f.mu.Lock()
	f.started++
	f.runCtx = ctx
	f.mu.Unlock()
	defer close(f.runEnded)
	<-ctx.Done()
	return ctx.Err()
}

func (f *fakeScript) Close(context.Context) error {
	f.mu.Lock()
	f.closed++
	f.mu.Unlock()
	return nil
}

func testSupervisor(t *testing.T) (*Supervisor, string) {
	t.Helper()
	root := t.TempDir()
	logs := filepath.Join(t.TempDir(), "logs")
	return NewSupervisor(root, logs, "token", slog.Default()), root
}

func scriptEntry(t *testing.T, root, id, content string) string {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "plugin.js")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func scriptStartRequest(id, entry string) StartRequest {
	return StartRequest{
		PluginID: id, Entry: entry, Runtime: pluginpkg.RuntimeScript, Engine: pluginpkg.EngineJS,
		Manifest: []byte(`{"protocol":"relaybot.ext/v1","kind":"plugin","id":"` + id + `","version":"1.0.0"}`),
		Env: map[string]string{
			"RELAYBOT_HOST_URL":        "http://127.0.0.1:8090",
			"RELAYBOT_BOOTSTRAP_TOKEN": "token-" + id,
		},
	}
}

func TestStartDispatchesScriptWithoutChildExecutable(t *testing.T) {
	supervisor, root := testSupervisor(t)
	fake := &fakeScript{runDone: make(chan struct{}), runEnded: make(chan struct{})}
	supervisor.scriptStarter = func(StartRequest, *os.File, *slog.Logger) (scriptHandle, error) {
		return fake, nil
	}
	// A process start would try to execute this file and fail; a script start
	// must never touch exec.
	entry := scriptEntry(t, root, "demo", "relaybot.onMessage(() => {})")
	status, err := supervisor.Start(context.Background(), scriptStartRequest("demo", entry))
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !status.Running || status.PID != 0 {
		t.Fatalf("status = %+v", status)
	}
	fake.mu.Lock()
	started := fake.started
	fake.mu.Unlock()
	if started != 1 {
		t.Fatalf("script starter calls = %d", started)
	}
	if _, err := supervisor.Start(context.Background(), scriptStartRequest("demo", entry)); err == nil {
		t.Fatal("second start was accepted")
	}
	if _, err := supervisor.Stop(context.Background(), "demo"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	select {
	case <-fake.runEnded:
	case <-time.After(3 * time.Second):
		t.Fatal("fake script did not stop")
	}
	fake.mu.Lock()
	closed := fake.closed
	fake.mu.Unlock()
	if closed != 1 {
		t.Fatalf("script close calls = %d", closed)
	}
	status = supervisor.Status("demo")
	if status.Running {
		t.Fatalf("plugin still running: %+v", status)
	}
}

func TestConcurrentStartReservesScript(t *testing.T) {
	supervisor, root := testSupervisor(t)
	fake := &fakeScript{runDone: make(chan struct{}), runEnded: make(chan struct{})}
	entered := make(chan struct{})
	release := make(chan struct{})
	supervisor.scriptStarter = func(StartRequest, *os.File, *slog.Logger) (scriptHandle, error) {
		close(entered)
		<-release
		return fake, nil
	}
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	entry := scriptEntry(t, root, "demo", "relaybot.onMessage(() => {})")
	first := make(chan error, 1)
	go func() {
		_, err := supervisor.Start(context.Background(), scriptStartRequest("demo", entry))
		first <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("script starter was not called")
	}
	if _, err := supervisor.Start(context.Background(), scriptStartRequest("demo", entry)); err == nil {
		t.Fatal("concurrent start while loading was accepted")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first start: %v", err)
	}
	if _, err := supervisor.Stop(context.Background(), "demo"); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

func TestScriptDataRootMatchesHostPluginsDir(t *testing.T) {
	supervisor, root := testSupervisor(t)
	want := filepath.Join(filepath.Dir(root), "plugins", "demo")
	if got := supervisor.scriptDataDir("demo"); got != want {
		t.Fatalf("default script data dir = %q, want %q", got, want)
	}
	custom := filepath.Join(root, "custom-plugins")
	supervisor.SetScriptDataRoot(custom)
	if got := supervisor.scriptDataDir("demo"); got != filepath.Join(custom, "demo") {
		t.Fatalf("overridden script data dir = %q", got)
	}
}

func TestStartDispatchesProcessRuntime(t *testing.T) {
	supervisor, root := testSupervisor(t)
	entry := scriptEntry(t, root, "proc", "not a real executable")
	supervisor.newCommand = func(string, ...string) *exec.Cmd {
		// Run the test binary without tests: this exercises the real process
		// lifecycle without depending on the entry file's format.
		return exec.Command(os.Args[0], "-test.run=^$")
	}
	request := StartRequest{PluginID: "proc", Entry: entry, Runtime: pluginpkg.RuntimeProcess}
	status, err := supervisor.Start(context.Background(), request)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if !status.Running || status.PID == 0 {
		t.Fatalf("status = %+v", status)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !supervisor.Status("proc").Running {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if supervisor.Status("proc").Running {
		_, _ = supervisor.Stop(context.Background(), "proc")
		t.Fatal("process did not exit")
	}
}

func TestChildEnvironmentDropsRunnerSecrets(t *testing.T) {
	for name := range runnerSecretEnv {
		t.Setenv(name, "must-not-leak")
	}
	t.Setenv("RELAYBOT_HOST_URL", "http://127.0.0.1:8090")
	env := childEnvironment(map[string]string{"RELAYBOT_PLUGIN_ID": "demo"})
	values := make(map[string]string, len(env))
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		values[strings.ToUpper(name)] = value
	}
	for name := range runnerSecretEnv {
		if _, ok := values[strings.ToUpper(name)]; ok {
			t.Errorf("%s leaked into the child environment", name)
		}
	}
	if values["RELAYBOT_HOST_URL"] != "http://127.0.0.1:8090" {
		t.Error("non-secret inherited environment was dropped")
	}
	if values["RELAYBOT_PLUGIN_ID"] != "demo" {
		t.Error("explicit child environment was not applied")
	}
}

func TestStartRejectsUnknownRuntimeAndEngine(t *testing.T) {
	supervisor, root := testSupervisor(t)
	entry := scriptEntry(t, root, "demo", "relaybot.onMessage(() => {})")
	request := scriptStartRequest("demo", entry)

	badRuntime := request
	badRuntime.Runtime = "native"
	if _, err := supervisor.Start(context.Background(), badRuntime); err == nil {
		t.Fatal("unknown runtime was accepted")
	}
	badEngine := request
	badEngine.Engine = "wasm"
	if _, err := supervisor.Start(context.Background(), badEngine); err == nil {
		t.Fatal("unknown engine was accepted")
	}
	noManifest := request
	noManifest.Manifest = nil
	if _, err := supervisor.Start(context.Background(), noManifest); err == nil {
		t.Fatal("script start without manifest was accepted")
	}
}
