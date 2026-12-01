package pluginhost

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/store"
)

func TestIdleTimerStopsProcessAndCallsPauseIt(t *testing.T) {
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	record := domain.Plugin{ID: "idle", Name: "Idle", Enabled: true}
	if err := st.UpsertPlugin(ctx, record); err != nil {
		t.Fatal(err)
	}
	supervisor := New(config.Config{
		DataDir: root, PluginsDir: filepath.Join(root, "plugins"), PluginIdleTimeout: 1,
	}, st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	inst := supervisor.instance(record)
	inst.mu.Lock()
	inst.running = true
	supervisor.scheduleIdleLocked(inst)
	inst.mu.Unlock()

	// A call in flight must cancel the armed timer and keep the process alive.
	endCall := supervisor.beginCall(inst)
	inst.mu.Lock()
	if inst.active != 1 || inst.idleTimer != nil {
		inst.mu.Unlock()
		t.Fatalf("beginCall active=%d timer=%v", inst.active, inst.idleTimer != nil)
	}
	inst.mu.Unlock()
	time.Sleep(1200 * time.Millisecond)
	inst.mu.Lock()
	running := inst.running
	inst.mu.Unlock()
	if !running {
		t.Fatal("idle timer stopped a plugin with an in-flight call")
	}
	endCall()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		inst.mu.Lock()
		running = inst.running
		inst.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if running {
		t.Fatal("idle plugin process was not stopped")
	}
	stored, found, err := st.GetPlugin(ctx, "idle")
	if err != nil || !found {
		t.Fatalf("read plugin: found=%v err=%v", found, err)
	}
	if stored.Status != "idle" {
		t.Fatalf("status = %q, want idle", stored.Status)
	}
}
