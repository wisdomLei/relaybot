//go:build windows

package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/wisdomLei/relaybot/internal/process"
)

const (
	lifecycleRoleEnv = "RELAYBOT_LIFECYCLE_ROLE"
	lifecyclePidEnv  = "RELAYBOT_LIFECYCLE_PIDS"
	lifecyclePortEnv = "RELAYBOT_LIFECYCLE_PORT"
)

// TestLifecycleTreeHelper is the stand-in for the runner -> adapter -> core
// chain. Role "runner" starts a second copy (role "child") that listens on the
// test port; both block until the shell or runner tears them down.
func TestLifecycleTreeHelper(t *testing.T) {
	role := os.Getenv(lifecycleRoleEnv)
	if role == "" {
		return
	}
	switch role {
	case "runner":
		child := exec.Command(os.Args[0], "-test.run=TestLifecycleTreeHelper")
		child.Env = append(os.Environ(), lifecycleRoleEnv+"=child")
		child.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "lifecycle helper child: %v\n", err)
			os.Exit(21)
		}
		lifecycleWritePids(os.Getenv(lifecyclePidEnv), os.Getpid(), child.Process.Pid)
	case "child":
		listener, err := net.Listen("tcp", "127.0.0.1:"+os.Getenv(lifecyclePortEnv))
		if err != nil {
			fmt.Fprintf(os.Stderr, "lifecycle helper listen: %v\n", err)
			os.Exit(22)
		}
		defer listener.Close()
	}
	// A timers-backed sleep keeps the runtime from reporting a deadlock while
	// this process stands in for a long-lived child.
	for {
		time.Sleep(time.Hour)
	}
}

// TestShellLifecycleHelper runs the real desktop shell in a separate process so
// the test can hard-kill it and observe the Job Object cleanup.
func TestShellLifecycleHelper(t *testing.T) {
	if os.Getenv("RELAYBOT_SHELL_HELPER") != "1" {
		return
	}
	root := os.Getenv("RELAYBOT_SHELL_ROOT")
	err := Run(Spec{
		Root: root, Executable: os.Args[0],
		HostArgs:   []string{"-test.run=TestFakeHostProcess"},
		RunnerArgs: []string{"-test.run=TestLifecycleTreeHelper"},
		NoTray:     true, NoBrowser: true, Silent: true,
		Context:         context.Background(),
		StartTimeout:    15 * time.Second,
		ShutdownTimeout: 5 * time.Second,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "shell helper: %v\n", err)
	}
}

type lifecyclePIDs struct {
	Parent int `json:"parent"`
	Child  int `json:"child"`
}

func lifecycleWritePids(path string, parent, child int) {
	if path == "" {
		return
	}
	payload, _ := json.Marshal(lifecyclePIDs{Parent: parent, Child: child})
	_ = os.WriteFile(path, payload, 0o600)
}

func lifecycleReadPids(path string) (lifecyclePIDs, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return lifecyclePIDs{}, err
	}
	var pids lifecyclePIDs
	if err := json.Unmarshal(raw, &pids); err != nil {
		return lifecyclePIDs{}, err
	}
	if pids.Parent == 0 || pids.Child == 0 {
		return lifecyclePIDs{}, fmt.Errorf("incomplete pid file %s", raw)
	}
	return pids, nil
}

func lifecycleWaitReplacementTree(t *testing.T, pidPath string, port int, old lifecyclePIDs) lifecyclePIDs {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		pids, err := lifecycleReadPids(pidPath)
		if err == nil && pids.Parent != old.Parent && pids.Child != old.Child && lifecyclePortAccepts(port) {
			return pids
		}
		if time.Now().After(deadline) {
			t.Fatalf("replacement runner tree did not start: pids=%v err=%v", pids, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func lifecyclePortAccepts(port int) bool {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func lifecycleWaitTree(t *testing.T, pidPath string, port int) lifecyclePIDs {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		pids, err := lifecycleReadPids(pidPath)
		if err == nil && lifecyclePortAccepts(port) {
			return pids
		}
		if time.Now().After(deadline) {
			t.Fatalf("runner tree did not start: pids=%v err=%v", pids, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func lifecycleWaitGone(t *testing.T, pids ...int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		var alive []int
		for _, pid := range pids {
			if pid > 0 && process.IsAlive(pid) {
				alive = append(alive, pid)
			}
		}
		if len(alive) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("processes still alive: %v", alive)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func lifecycleWaitPortReleased(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for lifecyclePortAccepts(port) {
		if time.Now().After(deadline) {
			t.Fatalf("port %d was not released", port)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// lifecycleAvoidRunnerPort keeps the test off the production runner port by
// giving the session an explicit isolated runner address.
func lifecycleAvoidRunnerPort(t *testing.T) {
	t.Helper()
	t.Setenv("RELAYBOT_DESKTOP_RUNNER_LISTEN", "127.0.0.1:"+strconv.Itoa(lifecycleFreePort(t)))
}

func lifecycleFreePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

// TestSessionStopKillsRunnerTree is the tray-exit path: session.stop() must
// terminate the runner, the adapter it started and the adapter's core.
func TestSessionStopKillsRunnerTree(t *testing.T) {
	lifecycleAvoidRunnerPort(t)
	root := t.TempDir()
	port := lifecycleFreePort(t)
	pidPath := filepath.Join(t.TempDir(), "pids.json")
	cfg := Config{DataDir: "data", LogDir: "logs", Listen: "127.0.0.1:" + strconv.Itoa(lifecycleFreePort(t))}
	if err := SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAYBOT_FAKE_HOST", "1")
	t.Setenv(lifecycleRoleEnv, "runner")
	t.Setenv(lifecyclePidEnv, pidPath)
	t.Setenv(lifecyclePortEnv, strconv.Itoa(port))

	spec := runtimeSpec{
		root: root, executable: os.Args[0],
		hostArgs:     []string{"-test.run=TestFakeHostProcess"},
		runnerArgs:   []string{"-test.run=TestLifecycleTreeHelper"},
		startTimeout: 15 * time.Second, shutdownTimeout: 5 * time.Second,
		logger: discardLogger(), noBrowser: true,
	}
	session := newSession(spec, cfg, discardLogger())
	if err := session.start(context.Background()); err != nil {
		t.Fatalf("session.start: %v", err)
	}
	pids := lifecycleWaitTree(t, pidPath, port)
	hostPID := session.runtime.PID

	session.stop()

	lifecycleWaitGone(t, hostPID, pids.Parent, pids.Child)
	lifecycleWaitPortReleased(t, port)
}

// TestAppRestartKillsOldRunnerTree is the host-restart path: the tray restart
// command stops the old session (host + runner) and starts a new one. The old
// runner tree must be gone before the new generation takes over.
func TestAppRestartKillsOldRunnerTree(t *testing.T) {
	lifecycleAvoidRunnerPort(t)
	root := t.TempDir()
	port := lifecycleFreePort(t)
	pidPath := filepath.Join(t.TempDir(), "pids.json")
	cfg := Config{DataDir: "data", LogDir: "logs", Listen: "127.0.0.1:" + strconv.Itoa(lifecycleFreePort(t))}
	if err := SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAYBOT_FAKE_HOST", "1")
	t.Setenv(lifecycleRoleEnv, "runner")
	t.Setenv(lifecyclePidEnv, pidPath)
	t.Setenv(lifecyclePortEnv, strconv.Itoa(port))

	spec := runtimeSpec{
		root: root, executable: os.Args[0],
		hostArgs:     []string{"-test.run=TestFakeHostProcess"},
		runnerArgs:   []string{"-test.run=TestLifecycleTreeHelper"},
		startTimeout: 15 * time.Second, shutdownTimeout: 5 * time.Second,
		logger: discardLogger(), noBrowser: true,
	}
	app := newApp(spec, cfg, LayoutFor(root, cfg), discardLogger())
	t.Cleanup(app.shutdown)
	if err := app.startSession(context.Background()); err != nil {
		t.Fatalf("startSession: %v", err)
	}
	old := lifecycleWaitTree(t, pidPath, port)

	if err := app.restart(context.Background()); err != nil {
		t.Fatalf("restart: %v", err)
	}
	lifecycleWaitGone(t, old.Parent, old.Child)
	replacement := lifecycleWaitReplacementTree(t, pidPath, port, old)
	if replacement.Parent == old.Parent || replacement.Child == old.Child {
		t.Fatalf("restart reused the old pids: old=%+v new=%+v", old, replacement)
	}
}

// TestSupervisorRunnerRestartKillsOldTree covers a runner restart driven by the
// shell supervisor: the old runner's adapter and core must go away, not stay
// behind while a new runner starts.
func TestSupervisorRunnerRestartKillsOldTree(t *testing.T) {
	port := lifecycleFreePort(t)
	pidPath := filepath.Join(t.TempDir(), "pids.json")
	supervisor := NewSupervisor(discardLogger())
	supervisor.backoff = func(int) time.Duration { return time.Hour }
	t.Cleanup(func() { supervisor.StopAll(5 * time.Second) })
	spec := ChildSpec{
		Name: "runner", Exe: os.Args[0],
		Args: []string{"-test.run=TestLifecycleTreeHelper"},
		Env: []string{
			lifecycleRoleEnv + "=runner",
			lifecyclePidEnv + "=" + pidPath,
			lifecyclePortEnv + "=" + strconv.Itoa(port),
		},
		LogPath: filepath.Join(t.TempDir(), "runner.log"), NewProcessGroup: true,
	}
	if err := supervisor.Add(spec); err != nil {
		t.Fatal(err)
	}
	if err := supervisor.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	pids := lifecycleWaitTree(t, pidPath, port)

	if err := supervisor.StopChild("runner", false, 10*time.Second); err != nil {
		t.Fatalf("StopChild: %v", err)
	}
	lifecycleWaitGone(t, pids.Parent, pids.Child)
	lifecycleWaitPortReleased(t, port)
}

// TestShellHardExitKillsWholeTree kills the shell without running its shutdown
// path. The Job Object must still remove host, runner, adapter and core.
func TestShellHardExitKillsWholeTree(t *testing.T) {
	lifecycleAvoidRunnerPort(t)
	root := t.TempDir()
	port := lifecycleFreePort(t)
	pidPath := filepath.Join(t.TempDir(), "pids.json")
	listenPort := lifecycleFreePort(t)
	cfg := Config{DataDir: "data", LogDir: "logs", Listen: "127.0.0.1:" + strconv.Itoa(listenPort)}
	if err := SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RELAYBOT_FAKE_HOST", "1")

	shell := exec.Command(os.Args[0], "-test.run=TestShellLifecycleHelper")
	shell.Env = append(os.Environ(),
		"RELAYBOT_SHELL_HELPER=1",
		"RELAYBOT_SHELL_ROOT="+root,
		lifecycleRoleEnv+"=runner",
		lifecyclePidEnv+"="+pidPath,
		lifecyclePortEnv+"="+strconv.Itoa(port))
	shell.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := shell.Start(); err != nil {
		t.Fatalf("start shell helper: %v", err)
	}
	shellPID := shell.Process.Pid
	t.Cleanup(func() {
		_ = process.KillTree(shellPID)
		_ = shell.Wait()
	})

	pids := lifecycleWaitTree(t, pidPath, port)
	runtime, err := ReadRuntime(LayoutFor(root, cfg).DataDir)
	if err != nil {
		t.Fatalf("read runtime.json: %v", err)
	}
	hostPID := runtime.PID

	// Terminate only the shell. Its Job Object handle closes with the process,
	// so the OS kills host, runner and the runner's descendants.
	identity, err := process.Identify(shellPID)
	if err != nil {
		t.Fatalf("identify shell: %v", err)
	}
	if err := process.KillExact(identity); err != nil {
		t.Fatalf("terminate shell: %v", err)
	}

	lifecycleWaitGone(t, hostPID, pids.Parent, pids.Child)
	lifecycleWaitPortReleased(t, port)
	if err := CheckHealth(context.Background(), runtime.Listen); err == nil {
		t.Fatal("host was still healthy after the shell was killed")
	}
}
