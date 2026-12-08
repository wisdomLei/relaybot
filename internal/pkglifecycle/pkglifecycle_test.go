package pkglifecycle_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/pkglifecycle"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
	"github.com/wisdomLei/relaybot/internal/store"
)

func TestCopyEnvDropsGuardHintCaseInsensitively(t *testing.T) {
	source := map[string]string{
		"KEEP":                 "1",
		"RELAYBOT_GUARD_PORTS": "9000",
		"relaybot_guard_ports": "9001",
		"OTHER":                "2",
	}
	env := pkglifecycle.CopyEnv(source, pluginrunner.GuardEnvKey)
	if len(env) != 2 || env["KEEP"] != "1" || env["OTHER"] != "2" {
		t.Fatalf("env = %+v", env)
	}
	// The copy is independent of the package's own map.
	env["KEEP"] = "changed"
	if source["KEEP"] != "1" {
		t.Fatal("CopyEnv aliased the source map")
	}
	if got := pkglifecycle.CopyEnv(nil, pluginrunner.GuardEnvKey); got == nil || len(got) != 0 {
		t.Fatalf("nil source = %+v, want an empty map", got)
	}
}

func TestBuildGuard(t *testing.T) {
	packageDir := filepath.Join("root", "packages", "demo", "1.2.0")
	entry := filepath.Join(packageDir, "bin", "demo.exe")
	ports := []string{"9000", "9001"}

	absolute, err := filepath.Abs("evil.exe")
	if err != nil {
		t.Fatal(err)
	}
	withPrivate := pkglifecycle.BuildGuard(entry, []string{
		"private/core.exe", "../escape.exe", absolute, ".", "private/missing.exe",
	}, packageDir, ports)
	if withPrivate.Root != filepath.Join("root", "packages", "demo") {
		t.Fatalf("root = %q", withPrivate.Root)
	}
	if len(withPrivate.Paths) != 3 ||
		withPrivate.Paths[0] != entry ||
		withPrivate.Paths[1] != filepath.Join(packageDir, "private", "core.exe") ||
		withPrivate.Paths[2] != filepath.Join(packageDir, "private", "missing.exe") {
		t.Fatalf("paths = %+v", withPrivate.Paths)
	}
	if len(withPrivate.Names) != 3 || withPrivate.Names[0] != "demo.exe" ||
		withPrivate.Names[1] != "core.exe" {
		t.Fatalf("names = %+v", withPrivate.Names)
	}
	if len(withPrivate.Ports) != 2 || withPrivate.Ports[0] != "9000" {
		t.Fatalf("ports = %+v", withPrivate.Ports)
	}

	nilPrivate := pkglifecycle.BuildGuard(entry, nil, packageDir, nil)
	if len(nilPrivate.Paths) != 1 || nilPrivate.Paths[0] != entry ||
		len(nilPrivate.Names) != 1 || nilPrivate.Names[0] != "demo.exe" ||
		nilPrivate.Root != filepath.Join("root", "packages", "demo") ||
		len(nilPrivate.Ports) != 0 {
		t.Fatalf("entry-only guard = %+v", nilPrivate)
	}
}

func TestRemovePackageDir(t *testing.T) {
	packages := t.TempDir()
	dir := filepath.Join(packages, "demo")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := pkglifecycle.RemovePackageDir(packages, "demo"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("package dir survived: %v", err)
	}
	if err := pkglifecycle.RemovePackageDir(packages, "missing"); err != nil {
		t.Fatalf("missing package: %v", err)
	}
	if err := pkglifecycle.RemovePackageDir("", "demo"); err != nil {
		t.Fatalf("unconfigured root: %v", err)
	}
}

func TestDisposeData(t *testing.T) {
	for _, disposition := range []string{"keep", "archive", "delete", "unknown-defaults-to-delete"} {
		t.Run(disposition, func(t *testing.T) {
			root := t.TempDir()
			dataDir := filepath.Join(root, "plugins")
			source := filepath.Join(dataDir, "demo")
			if err := os.MkdirAll(source, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(source, "state.json"), []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := pkglifecycle.DisposeData(dataDir, "demo", disposition, "plugin-archive", "plugin"); err != nil {
				t.Fatalf("dispose: %v", err)
			}
			_, statErr := os.Stat(source)
			switch disposition {
			case "keep":
				if statErr != nil {
					t.Fatalf("keep removed data: %v", statErr)
				}
			case "archive":
				if !os.IsNotExist(statErr) {
					t.Fatalf("archive left source: %v", statErr)
				}
				entries, err := os.ReadDir(filepath.Join(root, "plugin-archive"))
				if err != nil || len(entries) != 1 ||
					!strings.HasPrefix(entries[0].Name(), "demo-") {
					t.Fatalf("archive entries = %+v, err %v", entries, err)
				}
			default:
				if !os.IsNotExist(statErr) {
					t.Fatalf("delete kept data: %v", statErr)
				}
			}
		})
	}

	t.Run("missing data is a no-op", func(t *testing.T) {
		if err := pkglifecycle.DisposeData(t.TempDir(), "absent", "delete", "plugin-archive", "plugin"); err != nil {
			t.Fatalf("dispose missing: %v", err)
		}
	})
}

func TestWaitSessionGone(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		if err := pkglifecycle.WaitSessionGone(context.Background(),
			func() bool { return false }, time.Second, time.Millisecond,
			func() error { return errors.New("timeout") }); err != nil {
			t.Fatalf("wait: %v", err)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		sentinel := errors.New("timed out")
		err := pkglifecycle.WaitSessionGone(context.Background(),
			func() bool { return true }, 20*time.Millisecond, time.Millisecond,
			func() error { return sentinel })
		if !errors.Is(err, sentinel) {
			t.Fatalf("error = %v, want the timeout sentinel", err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := pkglifecycle.WaitSessionGone(ctx,
			func() bool { return true }, time.Hour, time.Hour,
			func() error { return errors.New("timeout") })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})
}

// TestInstallRecordAndSharedLifecycleCrossCheck runs the store CRUD of both
// installation kinds together with the shared package/data helpers, so the two
// refactors are exercised on one path.
func TestInstallRecordAndSharedLifecycleCrossCheck(t *testing.T) {
	for _, kind := range []string{"adapter", "plugin"} {
		t.Run(kind, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			st, err := store.Open(filepath.Join(root, "relaybot.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			packages := filepath.Join(root, "packages", kind+"s")
			dataDir := filepath.Join(root, kind+"s")
			id := "demo"
			if err := os.MkdirAll(filepath.Join(packages, id, "1.0.0"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(dataDir, id), 0o700); err != nil {
				t.Fatal(err)
			}

			var autostart bool
			switch kind {
			case "adapter":
				err = st.SaveAdapterInstallation(ctx, store.AdapterInstallation{
					AdapterID: id, Version: "1.0.0", Entry: filepath.Join(packages, id, "1.0.0", "app"),
				})
				if err == nil {
					_, _, err = st.AdapterInstallation(ctx, id)
				}
				if err == nil {
					err = st.SetAdapterAutostart(ctx, id, true)
				}
				if err == nil {
					var item store.AdapterInstallation
					var found bool
					item, found, err = st.AdapterInstallation(ctx, id)
					autostart = found && item.Autostart
				}
			case "plugin":
				err = st.SavePluginInstallation(ctx, store.PluginInstallation{
					PluginID: id, Version: "1.0.0", Entry: filepath.Join(packages, id, "1.0.0", "app"),
				})
				if err == nil {
					_, _, err = st.PluginInstallation(ctx, id)
				}
				if err == nil {
					err = st.SetPluginAutostart(ctx, id, true)
				}
				if err == nil {
					var item store.PluginInstallation
					var found bool
					item, found, err = st.PluginInstallation(ctx, id)
					autostart = found && item.Autostart
				}
			}
			if err != nil {
				t.Fatalf("store round trip: %v", err)
			}
			if !autostart {
				t.Fatal("autostart flag was not persisted")
			}

			archivePrefix := kind + "-archive"
			if err := pkglifecycle.DisposeData(dataDir, id, "archive", archivePrefix, kind); err != nil {
				t.Fatalf("dispose data: %v", err)
			}
			if _, err := os.Stat(filepath.Join(dataDir, id)); !os.IsNotExist(err) {
				t.Fatalf("data dir survived archive: %v", err)
			}
			if err := pkglifecycle.RemovePackageDir(packages, id); err != nil {
				t.Fatalf("remove package: %v", err)
			}
			if _, err := os.Stat(filepath.Join(packages, id)); !os.IsNotExist(err) {
				t.Fatalf("package dir survived removal: %v", err)
			}

			switch kind {
			case "adapter":
				err = st.DeleteAdapterInstallation(ctx, id)
			case "plugin":
				err = st.DeletePluginInstallation(ctx, id)
			}
			if err != nil {
				t.Fatalf("delete record: %v", err)
			}
		})
	}
}
