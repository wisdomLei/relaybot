package pluginruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func TestUninstallPluginDataDispositions(t *testing.T) {
	for _, disposition := range []string{UninstallKeep, UninstallArchive, UninstallDelete} {
		t.Run(disposition, func(t *testing.T) {
			runtime, _, _ := newTestRuntime(t)
			plugin := &fakePlugin{id: "robot", manifest: protocol.Manifest{
				Kind: protocol.KindPlugin, ID: "robot",
			}}
			runtime.PluginRegistered(plugin)
			dataDir := filepath.Join(runtime.data, "robot")
			if err := os.WriteFile(filepath.Join(dataDir, "state.json"), []byte("{}"), 0o600); err != nil {
				t.Fatalf("write plugin data: %v", err)
			}
			plugin.onShutdown = func() { runtime.PluginRemoved(plugin) }

			if err := runtime.UninstallPlugin(context.Background(), "robot", disposition); err != nil {
				t.Fatalf("uninstall: %v", err)
			}
			if plugin.shutdowns != 1 {
				t.Fatalf("shutdown calls = %d, want 1", plugin.shutdowns)
			}
			if _, online := runtime.PluginSessionFor("robot"); online {
				t.Fatal("session survived uninstall")
			}
			if _, found, err := runtime.store.PluginScopeState(context.Background(), "robot"); err != nil {
				t.Fatalf("read plugin state: %v", err)
			} else if found {
				t.Fatal("plugin rows survived uninstall")
			}
			_, statErr := os.Stat(dataDir)
			switch disposition {
			case UninstallKeep:
				if statErr != nil {
					t.Fatalf("keep removed data directory: %v", statErr)
				}
			case UninstallArchive:
				if !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("archive left source directory: %v", statErr)
				}
				entries, err := os.ReadDir(filepath.Join(filepath.Dir(runtime.data), "plugin-archive"))
				if err != nil {
					t.Fatalf("read archive: %v", err)
				}
				if len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), "robot-") {
					t.Fatalf("archive entries = %+v", entries)
				}
			case UninstallDelete:
				if !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("delete kept data directory: %v", statErr)
				}
			}
		})
	}
}

func TestUninstallPluginOfflineRemovesRowsWithoutShutdown(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	if err := runtime.store.EnsurePluginAccess(context.Background(), "robot", "blacklist", "scoped", "scoped"); err != nil {
		t.Fatalf("seed access: %v", err)
	}
	if err := runtime.UninstallPlugin(context.Background(), "robot", UninstallKeep); err != nil {
		t.Fatalf("uninstall offline: %v", err)
	}
	if _, found, err := runtime.store.PluginScopeState(context.Background(), "robot"); err != nil {
		t.Fatalf("read: %v", err)
	} else if found {
		t.Fatal("offline plugin rows survived uninstall")
	}
}

func TestUninstallPluginAbortsWhenSessionDoesNotExit(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	runtime.shutdownWait = 50 * time.Millisecond
	plugin := &fakePlugin{id: "robot", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "robot",
	}}
	runtime.PluginRegistered(plugin)

	err := runtime.UninstallPlugin(context.Background(), "robot", UninstallDelete)
	if !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("error = %v, want unavailable", err)
	}
	if _, online := runtime.PluginSessionFor("robot"); !online {
		t.Fatal("session was dropped although uninstall aborted")
	}
	if _, err := os.Stat(filepath.Join(runtime.data, "robot")); err != nil {
		t.Fatalf("data directory removed on abort: %v", err)
	}
	if _, found, err := runtime.store.PluginScopeState(context.Background(), "robot"); err != nil {
		t.Fatalf("read: %v", err)
	} else if !found {
		t.Fatal("plugin rows removed on abort")
	}
}

func TestUninstallPluginRejectsUnknownDispositionAndBadID(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	if err := runtime.UninstallPlugin(context.Background(), "robot", "purge"); !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("disposition error = %v, want invalid", err)
	}
	if err := runtime.UninstallPlugin(context.Background(), "../robot", UninstallKeep); !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("id error = %v, want invalid", err)
	}
}
