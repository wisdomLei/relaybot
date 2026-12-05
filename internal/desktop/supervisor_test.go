package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// TestSupervisorHelperProcess is re-executed as the supervised child. In a
// normal test run it returns immediately; the supervisor sets
// RELAYBOT_SUPERVISOR_HELPER=1 and the helper exits with a non-zero status to
// exercise restart backoff.
func TestSupervisorHelperProcess(t *testing.T) {
	if os.Getenv("RELAYBOT_SUPERVISOR_HELPER") != "1" {
		return
	}
	_, _ = os.Stdout.WriteString("supervisor helper start\n")
	if value := os.Getenv("RELAYBOT_HELPER_SLEEP_MS"); value != "" {
		if milliseconds, err := strconv.Atoi(value); err == nil && milliseconds > 0 {
			time.Sleep(time.Duration(milliseconds) * time.Millisecond)
		}
	}
	os.Exit(3)
}

func helperChild(t *testing.T, dir, sleepMS string) ChildSpec {
	t.Helper()
	return ChildSpec{
		Name:    "worker",
		Exe:     os.Args[0],
		Args:    []string{"-test.run=TestSupervisorHelperProcess"},
		Env:     []string{"RELAYBOT_SUPERVISOR_HELPER=1", "RELAYBOT_HELPER_SLEEP_MS=" + sleepMS},
		LogPath: filepath.Join(dir, "worker.log"),
	}
}

func TestSupervisorRestartsExitedChild(t *testing.T) {
	dir := t.TempDir()
	supervisor := NewSupervisor(discardLogger())
	supervisor.backoff = func(int) time.Duration { return 5 * time.Millisecond }
	supervisor.health = time.Hour
	if err := supervisor.Add(helperChild(t, dir, "5")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := supervisor.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		states := supervisor.Stats()
		if len(states) == 1 && states[0].Restarts >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child did not restart: %+v", states)
		}
		time.Sleep(10 * time.Millisecond)
	}
	supervisor.StopAll(3 * time.Second)
	states := supervisor.Stats()
	if len(states) != 1 || states[0].Running {
		t.Fatalf("child still running after StopAll: %+v", states)
	}
	info, err := os.Stat(filepath.Join(dir, "worker.log"))
	if err != nil || info.Size() == 0 {
		t.Fatalf("child log missing or empty: %v", err)
	}
}

func TestSupervisorStopChildKillsRunningProcess(t *testing.T) {
	dir := t.TempDir()
	supervisor := NewSupervisor(discardLogger())
	supervisor.backoff = func(int) time.Duration { return time.Hour }
	if err := supervisor.Add(helperChild(t, dir, "10000")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := supervisor.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		states := supervisor.Stats()
		if len(states) == 1 && states[0].Running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child never started: %+v", states)
		}
		time.Sleep(10 * time.Millisecond)
	}
	started := time.Now()
	if err := supervisor.StopChild("worker", false, 3*time.Second); err != nil {
		t.Fatalf("StopChild: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("StopChild took %s", elapsed)
	}
	supervisor.StopAll(2 * time.Second)
	states := supervisor.Stats()
	if len(states) != 1 || states[0].Running {
		t.Fatalf("child still running: %+v", states)
	}
}

func TestSupervisorRejectsMissingExecutable(t *testing.T) {
	supervisor := NewSupervisor(discardLogger())
	if err := supervisor.Add(ChildSpec{Name: "missing", Exe: filepath.Join(t.TempDir(), "nope.exe")}); err != nil {
		t.Fatal(err)
	}
	if err := supervisor.Start(context.Background()); err == nil {
		supervisor.StopAll(time.Second)
		t.Fatal("Start accepted a missing executable")
	}
}
