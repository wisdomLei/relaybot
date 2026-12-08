package pluginruntime

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
)

// probeSource is compiled into a small child executable for the end-to-end
// start test. It does exactly what a bin/ plugin needs from its working
// directory: read ./plugin.json relative to cwd. It reports cwd and the file
// contents through RELAYBOT_TEST_CWD_PROBE_OUT and exits non-zero when the
// relative read fails.
const probeSource = `package main

import (
	"encoding/json"
	"os"
)

func main() {
	cwd, cwdErr := os.Getwd()
	data, readErr := os.ReadFile("plugin.json")
	result := struct {
		Cwd        string ` + "`json:\"cwd\"`" + `
		PluginJSON string ` + "`json:\"pluginJson\"`" + `
		Error      string ` + "`json:\"error,omitempty\"`" + `
	}{Cwd: cwd, PluginJSON: string(data)}
	if cwdErr != nil {
		result.Error = cwdErr.Error()
	} else if readErr != nil {
		result.Error = readErr.Error()
	}
	raw, _ := json.Marshal(result)
	_ = os.WriteFile(os.Getenv("RELAYBOT_TEST_CWD_PROBE_OUT"), raw, 0o600)
	if result.Error != "" {
		os.Exit(1)
	}
}
`

// buildCWDProbe compiles probeSource into a real child executable. The test
// must launch a genuine process: the bug only shows through the runner's
// exec.Command path, which a fake runner cannot reproduce.
func buildCWDProbe(t *testing.T) []byte {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain is required to build the cwd probe helper")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "probe.go")
	if err := os.WriteFile(source, []byte(probeSource), 0o600); err != nil {
		t.Fatal(err)
	}
	name := "probe"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(dir, name)
	build := exec.Command("go", "build", "-o", binary, "probe.go")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOWORK=off", "GO111MODULE=off")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build cwd probe: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeProbePackage(t *testing.T, dir, entry string, probe []byte, probeOut string) (zipPath, pluginJSON string) {
	t.Helper()
	manifest := map[string]any{
		"protocol": "relaybot.ext/v1", "kind": "plugin",
		"id": "demo", "version": "1.2.0",
	}
	rawManifest, _ := json.Marshal(manifest)
	document, _ := json.Marshal(map[string]any{
		"id": "demo", "version": "1.2.0", "displayName": "Demo",
		"entry": entry, "manifest": json.RawMessage(rawManifest),
		// Env is the package's own declaration; the probe output path travels
		// through the production install -> start env path, not a test hook.
		"env": map[string]string{"RELAYBOT_TEST_CWD_PROBE_OUT": probeOut},
	})
	path := filepath.Join(dir, "demo.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range map[string][]byte{
		"plugin.json": document, entry: probe,
	} {
		item, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := item.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path, string(document)
}

// TestStartInstalledProcessPluginRunsInPackageRoot drives the whole production
// path: StartInstalled -> runner HTTP client -> supervisor.Start -> a real
// child process. The child resolves ./plugin.json relative to its cwd, so the
// test fails when the runner falls back to the entry's directory (the bin/
// layout bug) instead of using the package root from StartRequest.WorkDir.
func TestStartInstalledProcessPluginRunsInPackageRoot(t *testing.T) {
	probe := buildCWDProbe(t)
	for _, testCase := range []struct {
		name  string
		entry string
	}{
		{name: "bin entry", entry: "bin/" + probeName()},
		{name: "package root entry", entry: probeName()},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			runtime, _, _ := newTestRuntime(t)
			packages := filepath.Join(t.TempDir(), "packages")
			supervisor := pluginrunner.NewSupervisor(packages,
				filepath.Join(t.TempDir(), "logs"), "runner-token", nil)
			server := httptest.NewServer(supervisor.Handler())
			defer server.Close()
			defer func() {
				_, _ = supervisor.Stop(context.Background(), "demo")
			}()

			probeOut := filepath.Join(t.TempDir(), "probe.json")
			zipPath, wantPluginJSON := writeProbePackage(t, t.TempDir(), testCase.entry, probe, probeOut)
			runtime.SetInstaller(packages,
				pluginrunner.NewClient(server.URL, "runner-token"), "http://127.0.0.1:8091", nil)
			item, err := runtime.InstallPackage(context.Background(), zipPath)
			if err != nil {
				t.Fatalf("install: %v", err)
			}
			packageRoot := pluginpkg.PackageDir(packages, "demo", "1.2.0")
			if err := runtime.StartInstalled(context.Background(), "demo"); err != nil {
				t.Fatalf("start: %v", err)
			}

			result := waitForProbe(t, probeOut, supervisor, "demo")
			if result.Error != "" {
				t.Fatalf("child could not read ./plugin.json: %s (cwd %q)", result.Error, result.Cwd)
			}
			if result.PluginJSON != wantPluginJSON {
				t.Fatalf("child read plugin.json = %q, want %q", result.PluginJSON, wantPluginJSON)
			}
			assertSameDirectory(t, "child cwd", result.Cwd, "package root", packageRoot)
			if testCase.entry != probeName() {
				if entryDir := filepath.Dir(item.Entry); sameDir(result.Cwd, entryDir) {
					t.Fatalf("child cwd %q is the entry directory, not the package root", result.Cwd)
				}
			}
		})
	}
}

func probeName() string {
	if runtime.GOOS == "windows" {
		return "probe.exe"
	}
	return "probe"
}

type probeResult struct {
	Cwd        string `json:"cwd"`
	PluginJSON string `json:"pluginJson"`
	Error      string `json:"error"`
}

// waitForProbe waits for the child to finish and return its result. It also
// asserts the process exited cleanly, proving the relative read succeeded.
func waitForProbe(t *testing.T, path string, supervisor *pluginrunner.Supervisor, pluginID string) probeResult {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if status := supervisor.Status(pluginID); status.ExitCode != nil {
			if *status.ExitCode != 0 {
				t.Fatalf("child exited %d", *status.ExitCode)
			}
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("child did not write its probe result: %v", err)
	}
	var result probeResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("decode probe result %q: %v", raw, err)
	}
	if strings.TrimSpace(result.Cwd) == "" {
		t.Fatalf("probe result has no cwd: %s", raw)
	}
	return result
}

func sameDir(a, b string) bool {
	infoA, errA := os.Stat(a)
	infoB, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(infoA, infoB)
}

func assertSameDirectory(t *testing.T, nameA, a, nameB, b string) {
	t.Helper()
	if !sameDir(a, b) {
		t.Fatalf("%s %q is not %s %q", nameA, a, nameB, b)
	}
}
