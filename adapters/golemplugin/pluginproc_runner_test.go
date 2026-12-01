//go:build windows

package golemplugin_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"github.com/golemwx/sdk"
	sdkplugin "github.com/golemwx/sdk/plugin"
	hclog "github.com/hashicorp/go-hclog"
	hpluginrunner "github.com/hashicorp/go-plugin/runner"

	"relaybot/internal/pluginproc"
	"relaybot/internal/process"
)

const fixturePluginID = "subprocess-fixture"

type fixtureAccount struct{}

func (*fixtureAccount) Current(context.Context) (*sdk.Account, error) {
	return &sdk.Account{Username: "wxid_owner", Nickname: "Owner", Online: true}, nil
}

func TestRunnerStartsRealPluginInJobAndReleasesLock(t *testing.T) {
	binary := buildPluginFixture(t)
	installDir := t.TempDir()
	markerPath := filepath.Join(t.TempDir(), "lifecycle.log")
	lockPath := filepath.Join(installDir, "run", "plugin-"+fixturePluginID+".lock")
	job, err := process.NewJob(256 << 20)
	if err != nil {
		t.Fatalf("NewJob() error = %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })

	start := func() *sdkplugin.Client {
		t.Helper()
		spec := exec.Command(binary)
		runnerFactory := func(logger hclog.Logger, spec *exec.Cmd, _ string) (hpluginrunner.Runner, error) {
			return pluginproc.New(logger, pluginproc.Options{
				Executable: binary,
				Dir:        filepath.Dir(binary),
				Environment: []string{
					"GOLEM_PLUGIN_INSTALL_DIR=" + installDir,
					"GOLEM_FIXTURE_MARKER=" + markerPath,
					"GOLEM_FIXTURE_MODE=normal",
				},
				Spec:         spec,
				ExpectedPath: binary,
				Job:          job,
			})
		}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		client, startErr := sdkplugin.Start(ctx, sdkplugin.ClientOptions{
			Command:      spec,
			RunnerFunc:   runnerFactory,
			PluginID:     fixturePluginID,
			Host:         sdkplugin.NewHost(&fixtureAccount{}, nil, nil, nil, nil, nil, nil),
			DataRoot:     filepath.Join(installDir, "data", fixturePluginID),
			StartTimeout: 15 * time.Second,
		})
		if startErr != nil {
			t.Fatalf("Start() error = %v", startErr)
		}
		return client
	}

	client := start()
	t.Cleanup(func() { _ = client.Close() })
	descriptor := client.Descriptor()
	if descriptor.Metadata.ID != fixturePluginID {
		t.Fatalf("plugin ID = %q, want %q", descriptor.Metadata.ID, fixturePluginID)
	}
	pid := client.PID()
	if pid == "" {
		t.Fatal("plugin PID is empty")
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("plugin lock file is missing: %v", err)
	}
	if err := client.Load(t.Context()); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if err := client.Start(t.Context()); err != nil {
		t.Fatalf("Start lifecycle error = %v", err)
	}
	waitForFixtureMarker(t, markerPath, "host-current")
	if err := client.Unload(t.Context()); err != nil {
		t.Fatalf("Unload() error = %v", err)
	}
	if !client.Exited() {
		t.Fatal("Unload() returned before process exit was confirmed")
	}

	// The lock file is persistent; a fresh process must be able to acquire it.
	second := start()
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Unload(t.Context()); err != nil {
		t.Fatalf("second Unload() error = %v", err)
	}
}

func TestRunnerRejectsUnexpectedExecutableBeforeResume(t *testing.T) {
	binary := buildPluginFixture(t)
	installDir := t.TempDir()
	job, err := process.NewJob(0)
	if err != nil {
		t.Fatalf("NewJob() error = %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })
	spec := exec.Command(binary)
	expected := filepath.Join(filepath.Dir(binary), "different.exe")
	runner, err := pluginproc.New(hclog.NewNullLogger(), pluginproc.Options{
		Executable: binary,
		Dir:        filepath.Dir(binary),
		Environment: []string{
			"GOLEM_PLUGIN_INSTALL_DIR=" + installDir,
		},
		Spec:         spec,
		ExpectedPath: expected,
		Job:          job,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	err = runner.Start(context.Background())
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "does not match") {
		t.Fatalf("runner Start() error = %v, want executable mismatch", err)
	}
}

func TestRunnerAcceptsExecutableBehindJunction(t *testing.T) {
	binary := buildPluginFixture(t)
	realDir := t.TempDir()
	linkedReal := filepath.Join(realDir, "plugin-fixture.exe")
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.WriteFile(linkedReal, data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	linkDir := filepath.Join(t.TempDir(), "junction")
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", linkDir, realDir).CombinedOutput(); err != nil {
		t.Skipf("junction unavailable: %v %s", err, output)
	}
	linkedBinary := filepath.Join(linkDir, "plugin-fixture.exe")
	installDir := t.TempDir()
	job, err := process.NewJob(256 << 20)
	if err != nil {
		t.Fatalf("NewJob() error = %v", err)
	}
	t.Cleanup(func() { _ = job.Close() })
	runner, err := pluginproc.New(hclog.NewNullLogger(), pluginproc.Options{
		Executable: linkedBinary,
		Dir:        linkDir,
		Environment: []string{
			"GOLEM_PLUGIN_INSTALL_DIR=" + installDir,
		},
		Spec:         exec.Command(linkedBinary),
		ExpectedPath: linkedBinary,
		Job:          job,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if err := runner.Start(context.Background()); err != nil {
		t.Fatalf("runner Start() error = %v", err)
	}
	t.Cleanup(func() { _ = runner.Kill(context.Background()) })
}

func buildPluginFixture(t *testing.T) string {
	t.Helper()
	_, sourceFile, _, ok := goruntime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller() failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(sourceFile), "..", ".."))
	sourceDir := filepath.Join(root, "third_party", "golem-sdk", "plugin", "testdata", "subprocess")
	binary := filepath.Join(t.TempDir(), "plugin-fixture.exe")
	command := exec.Command("go", "build", "-o", binary, ".")
	command.Dir = sourceDir
	command.Env = append(os.Environ(), "GOWORK=off")
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("build plugin fixture: %v\n%s", err, output)
	}
	return binary
}

func waitForFixtureMarker(t *testing.T, path, value string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if fixtureMarkerCount(path, value) > 0 {
			return
		}
		if time.Now().After(deadline) {
			contents, _ := os.ReadFile(path)
			t.Fatalf("marker %q was not written; contents:\n%s", value, contents)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func fixtureMarkerCount(path, value string) int {
	contents, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	var count int
	for _, line := range strings.Split(string(contents), "\n") {
		if strings.TrimSpace(line) == value {
			count++
		}
	}
	return count
}
