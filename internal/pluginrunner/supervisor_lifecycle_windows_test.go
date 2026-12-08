//go:build windows

package pluginrunner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/wisdomLei/relaybot/internal/process"
)

// TestPluginHelperProcess is re-executed as a stand-in adapter. With role
// "parent" it starts a second copy of itself (role "child"); the child listens
// on RELAYBOT_PLUGIN_PORT and both block until killed. This mirrors the real
// adapter -> platform core tree that item 139 leaked.
func TestPluginHelperProcess(t *testing.T) {
	role := os.Getenv("RELAYBOT_PLUGIN_HELPER_ROLE")
	if role == "" {
		return
	}
	switch role {
	case "parent":
		child := exec.Command(os.Args[0], "-test.run=TestPluginHelperProcess")
		child.Env = append(os.Environ(), "RELAYBOT_PLUGIN_HELPER_ROLE=child")
		child.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
		if err := child.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "helper child start: %v\n", err)
			os.Exit(11)
		}
		writePidsFile(os.Getenv("RELAYBOT_PLUGIN_PIDS"), os.Getpid(), child.Process.Pid)
	case "child":
		port := os.Getenv("RELAYBOT_PLUGIN_PORT")
		if port == "" {
			os.Exit(12)
		}
		listener, err := net.Listen("tcp", "127.0.0.1:"+port)
		if err != nil {
			fmt.Fprintf(os.Stderr, "helper child listen: %v\n", err)
			os.Exit(13)
		}
		defer listener.Close()
	}
	// A timers-backed sleep keeps the runtime from reporting a deadlock while
	// this process stands in for a long-lived child.
	for {
		time.Sleep(time.Hour)
	}
}

// TestRunnerSupervisorHelper owns a real supervisor (and therefore a real Job
// Object) in a separate process. The test kills that process without touching
// its children and expects KILL_ON_JOB_CLOSE to remove the whole tree.
func TestRunnerSupervisorHelper(t *testing.T) {
	if os.Getenv("RELAYBOT_RUNNER_HELPER") != "1" {
		return
	}
	root := os.Getenv("RELAYBOT_RUNNER_HELPER_ROOT")
	logs := os.Getenv("RELAYBOT_RUNNER_HELPER_LOGS")
	supervisor := NewSupervisor(root, logs, "token", slog.Default())
	request := StartRequest{
		PluginID: "adapter-golem",
		Entry:    os.Args[0],
		Args:     []string{"-test.run=TestPluginHelperProcess"},
		Env: map[string]string{
			"RELAYBOT_PLUGIN_HELPER_ROLE": "parent",
			"RELAYBOT_PLUGIN_PIDS":        os.Getenv("RELAYBOT_PLUGIN_PIDS"),
			"RELAYBOT_PLUGIN_PORT":        os.Getenv("RELAYBOT_PLUGIN_PORT"),
		},
	}
	if _, err := supervisor.Start(context.Background(), request); err != nil {
		fmt.Fprintf(os.Stderr, "helper supervisor start: %v\n", err)
		os.Exit(14)
	}
	// A timers-backed sleep keeps the runtime from reporting a deadlock while
	// this process stands in for a long-lived child.
	for {
		time.Sleep(time.Hour)
	}
}

type treePIDs struct {
	Parent int `json:"parent"`
	Child  int `json:"child"`
}

func writePidsFile(path string, parent, child int) {
	if path == "" {
		return
	}
	payload, err := json.Marshal(treePIDs{Parent: parent, Child: child})
	if err != nil {
		return
	}
	_ = os.WriteFile(path, payload, 0o600)
}

func readPidsFile(path string) (treePIDs, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return treePIDs{}, err
	}
	var pids treePIDs
	if err := json.Unmarshal(raw, &pids); err != nil {
		return treePIDs{}, err
	}
	if pids.Parent == 0 || pids.Child == 0 {
		return treePIDs{}, fmt.Errorf("pid file %s is incomplete: %s", path, raw)
	}
	return pids, nil
}

func waitForTree(t *testing.T, pidPath string, port int) treePIDs {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		pids, err := readPidsFile(pidPath)
		if err == nil && portAccepts(port) {
			return pids
		}
		if time.Now().After(deadline) {
			t.Fatalf("stand-in tree did not start: pids=%v port=%d err=%v", pids, port, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// waitForReplacementTree waits for the pid file to be rewritten by the new
// instance; the stale file still holds the old pids when Start returns.
func waitForReplacementTree(t *testing.T, pidPath string, port int, stale treePIDs) treePIDs {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		pids, err := readPidsFile(pidPath)
		if err == nil && pids.Parent != stale.Parent && pids.Child != stale.Child && portAccepts(port) {
			return pids
		}
		if time.Now().After(deadline) {
			t.Fatalf("replacement tree did not start: pids=%v err=%v", pids, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func portAccepts(port int) bool {
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(port), 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func waitForProcessGone(t *testing.T, pids ...int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		alive := make([]int, 0, len(pids))
		for _, pid := range pids {
			if process.IsAlive(pid) {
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

func waitForPortReleased(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if !portAccepts(port) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("port %d is still accepting connections", port)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func copyExecutable(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target := filepath.Join(dir, "adapter.exe")
	dest, err := os.Create(target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dest, source); err != nil {
		_ = dest.Close()
		t.Fatal(err)
	}
	if err := dest.Close(); err != nil {
		t.Fatal(err)
	}
	return target
}

func helperRequest(t *testing.T, entry, pidPath string, port int) StartRequest {
	t.Helper()
	return StartRequest{
		PluginID: "adapter-golem",
		Entry:    entry,
		Args:     []string{"-test.run=TestPluginHelperProcess"},
		Env: map[string]string{
			"RELAYBOT_PLUGIN_HELPER_ROLE": "parent",
			"RELAYBOT_PLUGIN_PIDS":        pidPath,
			"RELAYBOT_PLUGIN_PORT":        strconv.Itoa(port),
		},
	}
}

// TestSupervisorShutdownKillsAdapterTree proves the runner's own shutdown path
// removes the adapter and the grandchild it spawned.
func TestSupervisorShutdownKillsAdapterTree(t *testing.T) {
	entry := os.Args[0]
	supervisor := NewSupervisor(filepath.Dir(entry), filepath.Join(t.TempDir(), "logs"), "token", discard())
	t.Cleanup(supervisor.Shutdown)

	pidPath := filepath.Join(t.TempDir(), "pids.json")
	port := freePort(t)
	if _, err := supervisor.Start(context.Background(), helperRequest(t, entry, pidPath, port)); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pids := waitForTree(t, pidPath, port)

	supervisor.Shutdown()

	waitForProcessGone(t, pids.Parent, pids.Child)
	waitForPortReleased(t, port)
}

// TestSupervisorGuardKillsStaleInstance covers the upgrade case: a leftover
// executable from an older version directory has a different absolute path, so
// only the package-root/name rule catches it. The grandchild core must go with
// it and the port it held must be free before the new instance starts.
func TestSupervisorGuardKillsStaleInstance(t *testing.T) {
	packageRoot := t.TempDir()
	staleExe := copyExecutable(t, filepath.Join(packageRoot, "v0"))
	currentExe := copyExecutable(t, filepath.Join(packageRoot, "v1"))

	pidPath := filepath.Join(t.TempDir(), "pids.json")
	port := freePort(t)
	stale := exec.Command(staleExe, "-test.run=TestPluginHelperProcess")
	stale.Env = append(os.Environ(),
		"RELAYBOT_PLUGIN_HELPER_ROLE=parent",
		"RELAYBOT_PLUGIN_PIDS="+pidPath,
		"RELAYBOT_PLUGIN_PORT="+strconv.Itoa(port))
	stale.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := stale.Start(); err != nil {
		t.Fatalf("start stale stand-in: %v", err)
	}
	stalePIDs := waitForTree(t, pidPath, port)
	t.Cleanup(func() {
		for _, pid := range []int{stalePIDs.Parent, stalePIDs.Child} {
			_ = process.KillTree(pid)
		}
		_ = stale.Wait()
	})

	supervisor := NewSupervisor(packageRoot, filepath.Join(t.TempDir(), "logs"), "token", discard())
	t.Cleanup(supervisor.Shutdown)

	request := helperRequest(t, currentExe, pidPath, port)
	request.Guard = &GuardSpec{
		Paths: []string{currentExe},
		Root:  packageRoot,
		Names: []string{filepath.Base(currentExe)},
		Ports: []string{strconv.Itoa(port)},
	}
	if _, err := supervisor.Start(context.Background(), request); err != nil {
		t.Fatalf("Start with stale instance: %v", err)
	}
	// The stale tree is gone and the old port was released before the new
	// instance was launched on the same port.
	waitForProcessGone(t, stalePIDs.Parent, stalePIDs.Child)
	replacement := waitForReplacementTree(t, pidPath, port, stalePIDs)
	if _, err := supervisor.Stop(context.Background(), "adapter-golem"); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitForProcessGone(t, replacement.Parent, replacement.Child)
	waitForPortReleased(t, port)
}

// TestSupervisorGuardRefusesBusyPort verifies the second anti-duplicate rule:
// when a declared fixed port is still listening after stale cleanup, the start
// is refused with a clear error instead of letting two instances fight.
func TestSupervisorGuardRefusesBusyPort(t *testing.T) {
	entry := os.Args[0]
	supervisor := NewSupervisor(filepath.Dir(entry), filepath.Join(t.TempDir(), "logs"), "token", discard())
	t.Cleanup(supervisor.Shutdown)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port

	pidPath := filepath.Join(t.TempDir(), "pids.json")
	request := helperRequest(t, entry, pidPath, port)
	request.Guard = &GuardSpec{Ports: []string{strconv.Itoa(port)}}
	if _, err := supervisor.Start(context.Background(), request); err == nil {
		t.Fatal("Start accepted a request while its guarded port was busy")
	} else if !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("Start error = %v, want a clear port conflict", err)
	}
	if _, err := os.Stat(pidPath); !os.IsNotExist(err) {
		t.Fatalf("a child was launched despite the busy port: %v", err)
	}
}

// TestSupervisorGuardKeepsOtherManagedInstances makes sure the guard only
// removes stale processes: another live instance this runner manages (same
// executable, different plugin id) must survive.
func TestSupervisorGuardKeepsOtherManagedInstances(t *testing.T) {
	entry := os.Args[0]
	supervisor := NewSupervisor(filepath.Dir(entry), filepath.Join(t.TempDir(), "logs"), "token", discard())
	t.Cleanup(supervisor.Shutdown)

	firstPidPath := filepath.Join(t.TempDir(), "first.json")
	firstPort := freePort(t)
	first := helperRequest(t, entry, firstPidPath, firstPort)
	first.PluginID = "adapter-first"
	first.Env["RELAYBOT_PLUGIN_HELPER_ROLE"] = "child"
	if _, err := supervisor.Start(context.Background(), first); err != nil {
		t.Fatalf("Start first: %v", err)
	}
	waitForPort(t, firstPort)

	secondPidPath := filepath.Join(t.TempDir(), "second.json")
	secondPort := freePort(t)
	second := helperRequest(t, entry, secondPidPath, secondPort)
	second.PluginID = "adapter-second"
	second.Guard = &GuardSpec{
		Paths: []string{entry},
		Root:  filepath.Dir(entry),
		Names: []string{filepath.Base(entry)},
	}
	if _, err := supervisor.Start(context.Background(), second); err != nil {
		t.Fatalf("Start second: %v", err)
	}
	waitForPort(t, secondPort)
	if !portAccepts(firstPort) {
		t.Fatal("the guard killed the already managed first instance")
	}
}

func waitForPort(t *testing.T, port int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !portAccepts(port) {
		if time.Now().After(deadline) {
			t.Fatalf("port %d never became ready", port)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestRunnerJobKillsChildrenWhenRunnerDies is the strongest guarantee: the
// runner is terminated without a tree kill, and the Job Object closed by the
// OS takes the adapter and its core with it.
func TestRunnerJobKillsChildrenWhenRunnerDies(t *testing.T) {
	entry := os.Args[0]
	pidPath := filepath.Join(t.TempDir(), "pids.json")
	port := freePort(t)

	helper := exec.Command(entry, "-test.run=TestRunnerSupervisorHelper")
	helper.Env = append(os.Environ(),
		"RELAYBOT_RUNNER_HELPER=1",
		"RELAYBOT_RUNNER_HELPER_ROOT="+filepath.Dir(entry),
		"RELAYBOT_RUNNER_HELPER_LOGS="+filepath.Join(t.TempDir(), "logs"),
		"RELAYBOT_PLUGIN_PIDS="+pidPath,
		"RELAYBOT_PLUGIN_PORT="+strconv.Itoa(port))
	helper.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: windows.CREATE_NO_WINDOW}
	if err := helper.Start(); err != nil {
		t.Fatalf("start runner helper: %v", err)
	}
	helperPID := helper.Process.Pid
	t.Cleanup(func() {
		_ = process.KillTree(helperPID)
		_ = helper.Wait()
	})
	pids := waitForTree(t, pidPath, port)

	// Terminate only the runner process, deliberately not its tree.
	identity, err := process.Identify(helperPID)
	if err != nil {
		t.Fatalf("identify runner helper: %v", err)
	}
	if err := process.KillExact(identity); err != nil {
		t.Fatalf("terminate runner helper: %v", err)
	}
	waitForProcessGone(t, pids.Parent, pids.Child)
	waitForPortReleased(t, port)
}

func discard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}
