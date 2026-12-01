package pluginhost

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/store"
)

type fakeRemote struct {
	mu        sync.Mutex
	attached  map[string]bool
	specs     []domain.PluginSpec
	capCalls  []pluginabi.CapabilityRequest
	cmdCalls  []pluginabi.Invocation
	timeouts  []time.Duration
	capResult pluginabi.CapabilityResult
	err       error
}

func (f *fakeRemote) Attached(pluginID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attached[pluginID]
}

func (f *fakeRemote) InvokeCapability(_ context.Context, _ string, request pluginabi.CapabilityRequest, timeout time.Duration) (pluginabi.CapabilityResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.capCalls = append(f.capCalls, request)
	f.timeouts = append(f.timeouts, timeout)
	return f.capResult, f.err
}

func (f *fakeRemote) InvokeCommand(_ context.Context, _ string, invocation pluginabi.Invocation, timeout time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmdCalls = append(f.cmdCalls, invocation)
	f.timeouts = append(f.timeouts, timeout)
	return f.err
}

func (f *fakeRemote) Specs() []domain.PluginSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]domain.PluginSpec(nil), f.specs...)
}

func newRemoteSupervisor(t *testing.T) (*Supervisor, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "plugins.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(config.Config{DefaultConcurrency: 4, DefaultTimeout: 15}, st, nil, nil, logger), st
}

func installPlugin(t *testing.T, st *store.Store, enabled bool, timeoutSeconds int) {
	t.Helper()
	if err := st.UpsertPlugin(context.Background(), domain.Plugin{
		ID: "echo", Name: "Echo", Version: "1.0.0", Enabled: enabled,
		TimeoutSeconds: timeoutSeconds, Concurrency: 2,
	}); err != nil {
		t.Fatalf("upsert plugin: %v", err)
	}
}

func TestRemoteCapabilityAndCommandRouteBeforeLocal(t *testing.T) {
	supervisor, st := newRemoteSupervisor(t)
	installPlugin(t, st, false, 15)
	remote := &fakeRemote{
		attached:  map[string]bool{"echo": true},
		capResult: pluginabi.CapabilityResult{ContentType: "text/plain", Payload: []byte("remote")},
	}
	supervisor.AttachRemote(remote)

	result, err := supervisor.Call(context.Background(), "echo",
		pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword, Payload: []byte("{}")})
	if err != nil {
		t.Fatalf("remote capability: %v", err)
	}
	if string(result.Payload) != "remote" {
		t.Fatalf("result = %q", result.Payload)
	}
	if len(remote.capCalls) != 1 {
		t.Fatalf("remote calls = %d, want 1", len(remote.capCalls))
	}
	if err := supervisor.CallCommand(context.Background(), "echo", pluginabi.Invocation{Raw: "/echo hi"}); err != nil {
		t.Fatalf("remote command: %v", err)
	}
	if len(remote.cmdCalls) != 1 || remote.cmdCalls[0].Raw != "/echo hi" {
		t.Fatalf("remote commands = %+v", remote.cmdCalls)
	}
	stats, err := st.Stats(context.Background())
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if stats.PluginCalls != 2 {
		t.Fatalf("plugin calls recorded = %d, want 2", stats.PluginCalls)
	}
	if supervisor.lookup("echo") != nil {
		t.Fatal("remote routing created a local instance")
	}
}

func TestRemoteTimeoutUsesPluginSettings(t *testing.T) {
	supervisor, st := newRemoteSupervisor(t)
	installPlugin(t, st, false, 42)
	remote := &fakeRemote{attached: map[string]bool{"echo": true}}
	supervisor.AttachRemote(remote)

	if _, err := supervisor.Call(context.Background(), "echo",
		pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword}); err != nil {
		t.Fatalf("call: %v", err)
	}
	if len(remote.timeouts) != 1 || remote.timeouts[0] != 42*time.Second {
		t.Fatalf("timeout = %v, want 42s", remote.timeouts)
	}
	if _, err := supervisor.Call(context.Background(), "echo",
		pluginabi.CapabilityRequest{Name: domain.CapabilityAI}); err != nil {
		t.Fatalf("ai call: %v", err)
	}
	if remote.timeouts[1] != aiTimeout {
		t.Fatalf("ai timeout = %v, want %v", remote.timeouts[1], aiTimeout)
	}
}

func TestRemoteBlocksLocalStartAndEnable(t *testing.T) {
	supervisor, st := newRemoteSupervisor(t)
	installPlugin(t, st, true, 15)
	remote := &fakeRemote{attached: map[string]bool{"echo": true}}
	supervisor.AttachRemote(remote)

	if err := supervisor.StartPlugin(context.Background(), "echo"); err == nil || !strings.Contains(err.Error(), "development host") {
		t.Fatalf("StartPlugin error = %v", err)
	}
	if err := supervisor.SetEnabled(context.Background(), "echo", true); err == nil || !strings.Contains(err.Error(), "development host") {
		t.Fatalf("SetEnabled error = %v", err)
	}

	installPlugin(t, st, false, 15)
	if err := supervisor.SetEnabled(context.Background(), "echo", true); err == nil || !strings.Contains(err.Error(), "development host") {
		t.Fatalf("SetEnabled error = %v", err)
	}
	record, found, err := st.GetPlugin(context.Background(), "echo")
	if err != nil || !found {
		t.Fatalf("get plugin: %v %v", found, err)
	}
	if record.Enabled {
		t.Fatal("remote session still allowed the local plugin to be enabled")
	}
}

func TestLocalConflictReportsEnabledPlugin(t *testing.T) {
	supervisor, st := newRemoteSupervisor(t)
	installPlugin(t, st, true, 15)
	reason, err := supervisor.LocalConflict(context.Background(), "echo")
	if err != nil {
		t.Fatalf("conflict: %v", err)
	}
	if reason == "" {
		t.Fatal("enabled plugin should conflict")
	}
	installPlugin(t, st, false, 15)
	reason, err = supervisor.LocalConflict(context.Background(), "echo")
	if err != nil {
		t.Fatalf("conflict: %v", err)
	}
	if reason != "" {
		t.Fatalf("disabled plugin conflict = %q", reason)
	}
}

func TestRemoteSpecsAndCapabilityOwnership(t *testing.T) {
	supervisor, _ := newRemoteSupervisor(t)
	remote := &fakeRemote{
		attached: map[string]bool{"echo": true},
		specs:    []domain.PluginSpec{{ID: "echo", Name: "Echo (dev)"}},
	}
	supervisor.AttachRemote(remote)
	specs := supervisor.RemoteSpecs()
	if len(specs) != 1 || specs[0].Name != "Echo (dev)" {
		t.Fatalf("remote specs = %+v", specs)
	}

	spec := []pluginabi.CapabilitySpec{{Name: domain.CapabilityKeyword}}
	if err := supervisor.ReserveRemoteCapabilities("echo", spec); err != nil {
		t.Fatalf("reserve echo: %v", err)
	}
	// Keyword capability is per-plugin: several plugins can provide it.
	if err := supervisor.ReserveRemoteCapabilities("other", spec); err != nil {
		t.Fatalf("reserve other: %v", err)
	}
	if _, err := supervisor.CallFrom(context.Background(), "caller",
		pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword}); err == nil {
		t.Fatal("ambiguous capability call should fail")
	}
	supervisor.ReleaseRemoteCapabilities("echo")
	supervisor.mu.Lock()
	owners := append([]string(nil), supervisor.capOwners[strings.ToLower(domain.CapabilityKeyword)]...)
	supervisor.mu.Unlock()
	if len(owners) != 1 || owners[0] != "other" {
		t.Fatalf("owners = %#v", owners)
	}
	supervisor.ReleaseRemoteCapabilities("other")
}

func TestRemoteErrorDoesNotCreateLocalInstance(t *testing.T) {
	supervisor, st := newRemoteSupervisor(t)
	installPlugin(t, st, false, 15)
	remote := &fakeRemote{
		attached: map[string]bool{"echo": true},
		err:      context.DeadlineExceeded,
	}
	supervisor.AttachRemote(remote)
	if _, err := supervisor.Call(context.Background(), "echo",
		pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword}); err == nil {
		t.Fatal("expected the remote error")
	}
	if supervisor.lookup("echo") != nil {
		t.Fatal("remote error started a local instance")
	}
}
