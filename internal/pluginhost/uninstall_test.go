package pluginhost

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/store"
)

func newUninstallSupervisor(t *testing.T) (*Supervisor, *store.Store) {
	t.Helper()
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := config.Config{
		DataDir:    root,
		PluginsDir: filepath.Join(root, "plugins"),
	}
	return New(cfg, st, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))), st
}

func TestUninstallUploadedPluginRemovesFilesButKeepsData(t *testing.T) {
	ctx := context.Background()
	supervisor, st := newUninstallSupervisor(t)
	if err := st.UpsertPlugin(ctx, domain.Plugin{
		ID: "demo", Name: "Demo", Version: "1.0.0",
	}); err != nil {
		t.Fatal(err)
	}
	overrideVersion := filepath.Join(supervisor.overrideVersionsDir("demo"), "v1")
	if err := os.MkdirAll(overrideVersion, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(overrideVersion, "plugin.exe"), []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(supervisor.pluginRoot("demo"), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "keep.db"), []byte("user data"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := supervisor.Uninstall(ctx, "demo"); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if _, found, err := st.GetPlugin(ctx, "demo"); err != nil || found {
		t.Fatalf("plugin row still exists: found=%v err=%v", found, err)
	}
	if _, err := os.Stat(supervisor.overrideRoot("demo")); !os.IsNotExist(err) {
		t.Fatalf("override files were not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keep.db")); err != nil {
		t.Fatalf("plugin data was removed: %v", err)
	}
}

func TestUninstallRejectsBuiltinAndSystemPlugins(t *testing.T) {
	ctx := context.Background()
	supervisor, st := newUninstallSupervisor(t)
	for _, record := range []domain.Plugin{
		{ID: "builtin", Name: "Builtin", Builtin: true},
		{ID: "system", Name: "System", Builtin: true, System: true},
	} {
		if err := st.UpsertPlugin(ctx, record); err != nil {
			t.Fatal(err)
		}
		if err := supervisor.Uninstall(ctx, record.ID); err == nil {
			t.Fatalf("%s plugin was uninstalled", record.ID)
		}
	}
	if err := supervisor.Uninstall(ctx, "missing"); err == nil ||
		!strings.Contains(err.Error(), "未安装") {
		t.Fatalf("missing plugin error = %v", err)
	}
}
