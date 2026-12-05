package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunnerDataRootDefaultsNextToPackages(t *testing.T) {
	t.Setenv("RELAYBOT_RUNNER_DATA_DIR", "")
	packages := filepath.Join("data", "packages")
	want := filepath.Join("data", "plugins")
	if got := runnerDataRoot(packages); got != want {
		t.Fatalf("runnerDataRoot = %q, want %q", got, want)
	}
}

func TestRunnerDataRootHonoursOverride(t *testing.T) {
	custom := filepath.Join("custom", "plugins")
	t.Setenv("RELAYBOT_RUNNER_DATA_DIR", custom)
	if got := runnerDataRoot(filepath.Join("data", "packages")); got != custom {
		t.Fatalf("runnerDataRoot = %q, want %q", got, custom)
	}
}

func TestRunnerPackageRootDefaultsAndOverrides(t *testing.T) {
	t.Setenv("RELAYBOT_PACKAGE_ROOT", "")
	t.Setenv("RELAYBOT_PLUGIN_PACKAGES_DIR", "")
	if got, want := runnerPackageRoot(), filepath.Join("data", "packages"); got != want {
		t.Fatalf("runnerPackageRoot = %q, want %q", got, want)
	}

	t.Setenv("RELAYBOT_PACKAGE_ROOT", filepath.Join("custom", "packages"))
	t.Setenv("RELAYBOT_PLUGIN_PACKAGES_DIR", filepath.Join("ignored", "plugins"))
	if got, want := runnerPackageRoot(), filepath.Join("custom", "packages"); got != want {
		t.Fatalf("runnerPackageRoot = %q, want %q", got, want)
	}
}

func TestLinuxInstallScriptUsesSharedPackageRoot(t *testing.T) {
	// scripts/ is a local, gitignored deployment directory; skip when the
	// checkout does not carry it.
	path := filepath.Join("..", "..", "scripts", "linux", "install.sh")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("linux install script is not present in this checkout")
		}
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, "RELAYBOT_PACKAGE_ROOT=$ROOT/data/packages") {
		t.Fatalf("install.sh does not set the shared package root:\n%s", script)
	}
	if strings.Contains(script, "RELAYBOT_PLUGIN_PACKAGES_DIR=") {
		t.Fatalf("install.sh still sets the legacy package variable:\n%s", script)
	}
	if !strings.Contains(script, "RELAYBOT_RUNNER_DATA_DIR=$ROOT/data/plugins") {
		t.Fatalf("install.sh does not keep the plugin data root:\n%s", script)
	}
}

func TestRunnerPackageRootAcceptsLegacyPluginDir(t *testing.T) {
	t.Setenv("RELAYBOT_PACKAGE_ROOT", "")
	t.Setenv("RELAYBOT_PLUGIN_PACKAGES_DIR", filepath.Join("data", "packages", "plugins"))
	if got, want := runnerPackageRoot(), filepath.Join("data", "packages"); got != want {
		t.Fatalf("legacy plugins dir: runnerPackageRoot = %q, want %q", got, want)
	}

	t.Setenv("RELAYBOT_PLUGIN_PACKAGES_DIR", filepath.Join("data", "plugin-packages"))
	if got, want := runnerPackageRoot(), filepath.Join("data"); got != want {
		t.Fatalf("legacy plugin-packages dir: runnerPackageRoot = %q, want %q", got, want)
	}
}
