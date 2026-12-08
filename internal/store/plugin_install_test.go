package store

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

func TestPluginInstallationRoundTripRuntimeMetadata(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	item := PluginInstallation{
		PluginID: "scripted", Version: "1.0.0", DisplayName: "Scripted",
		Entry:          "/packages/scripted/1.0.0/plugin.js",
		Manifest:       json.RawMessage(`{"protocol":"relaybot.ext/v1","kind":"plugin","id":"scripted","version":"1.0.0"}`),
		PackageHash:    "package",
		ExecutableHash: "entry",
		Runtime:        pluginpkg.RuntimeScript,
		Engine:         pluginpkg.EngineJS,
		Limits: pluginpkg.Limits{
			TimeoutMs: 2500, MemoryMb: 32, MaxResponseBytes: 4096,
		},
		RuntimePermissions: pluginpkg.Permissions{
			Network: []string{"api.example.com", "127.0.0.1:8080"},
			Storage: true,
		},
	}
	if err := st.SavePluginInstallation(ctx, item); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, found, err := st.PluginInstallation(ctx, "scripted")
	if err != nil || !found {
		t.Fatalf("load: found=%v err=%v", found, err)
	}
	if loaded.Runtime != pluginpkg.RuntimeScript || loaded.Engine != pluginpkg.EngineJS {
		t.Fatalf("runtime metadata = %+v", loaded)
	}
	if loaded.Limits != item.Limits {
		t.Fatalf("limits = %+v, want %+v", loaded.Limits, item.Limits)
	}
	if !loaded.RuntimePermissions.Storage || len(loaded.RuntimePermissions.Network) != 2 {
		t.Fatalf("permissions = %+v", loaded.RuntimePermissions)
	}
}

func TestPluginInstallationOldRowDefaultsToProcess(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	// Simulate a row written by a host that predates script plugins: the new
	// columns are omitted and their schema defaults must apply.
	_, err := st.DB().ExecContext(ctx, `
		INSERT INTO plugin_installations(
			plugin_id, version, display_name, entry, args_json, env_json, autostart,
			manifest_json, package_hash, executable_hash, installed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"legacy", "0.9.0", "Legacy", "/packages/legacy/0.9.0/plugin.exe",
		"[]", "{}", 1, `{"protocol":"relaybot.ext/v1","kind":"plugin","id":"legacy","version":"0.9.0"}`,
		"package", "entry", "2024-01-01T00:00:00Z")
	if err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	loaded, found, err := st.PluginInstallation(ctx, "legacy")
	if err != nil || !found {
		t.Fatalf("load legacy: found=%v err=%v", found, err)
	}
	if loaded.Runtime != pluginpkg.RuntimeProcess {
		t.Fatalf("runtime = %q, want process", loaded.Runtime)
	}
	if loaded.Engine != "" {
		t.Fatalf("engine = %q, want empty", loaded.Engine)
	}
	if loaded.Limits != (pluginpkg.Limits{}) {
		t.Fatalf("limits = %+v", loaded.Limits)
	}
	if loaded.RuntimePermissions.Storage || len(loaded.RuntimePermissions.Network) != 0 {
		t.Fatalf("permissions = %+v", loaded.RuntimePermissions)
	}
}
