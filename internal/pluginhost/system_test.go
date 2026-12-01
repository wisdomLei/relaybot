package pluginhost

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/store"
)

func TestValidateSystemManifest(t *testing.T) {
	existing := domain.Plugin{ID: "ai", System: true}
	if err := validateSystemManifest(existing, true, true, domain.PluginManifest{ID: "ai"}); err == nil {
		t.Fatal("an update that drops system:true was accepted")
	}
	if err := validateSystemManifest(existing, true, true, domain.PluginManifest{ID: "ai", System: true}); err != nil {
		t.Fatalf("valid update was rejected: %v", err)
	}
	if err := validateSystemManifest(domain.Plugin{}, false, false, domain.PluginManifest{ID: "x", System: true}); err == nil {
		t.Fatal("an uploaded plugin was allowed to declare itself system")
	}
	if err := validateSystemManifest(domain.Plugin{}, false, true, domain.PluginManifest{ID: "ai", System: true}); err != nil {
		t.Fatalf("builtin system plugin was rejected: %v", err)
	}
}

func TestSystemPluginCannotBeDisabled(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "plugins.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertPlugin(ctx, domain.Plugin{
		ID: "ai", Name: "AI", Version: "1.0.0", Enabled: true, System: true,
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	supervisor := New(config.Config{DefaultConcurrency: 1, DefaultTimeout: 10}, st, nil, nil, logger)
	_ = supervisor
	if err := supervisor.SetEnabled(ctx, "ai", false); err == nil ||
		!strings.Contains(err.Error(), "系统级插件") {
		t.Fatalf("disabling a system plugin should fail, got %v", err)
	}
	record, found, err := st.GetPlugin(ctx, "ai")
	if err != nil || !found {
		t.Fatalf("read plugin: %v", err)
	}
	if !record.Enabled {
		t.Fatal("system plugin was disabled in the store")
	}
}

func TestResetToBuiltinRejectsSystemPlugin(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "plugins.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.UpsertPlugin(ctx, domain.Plugin{
		ID: "ai", Name: "AI", Version: "1.0.0", Enabled: true, System: true,
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	supervisor := New(config.Config{PluginsDir: t.TempDir()}, st, nil, nil, logger)
	if _, err := supervisor.ResetToBuiltin(ctx, "ai"); err == nil ||
		!strings.Contains(err.Error(), "系统级插件") {
		t.Fatalf("reset should be rejected, got %v", err)
	}
}
