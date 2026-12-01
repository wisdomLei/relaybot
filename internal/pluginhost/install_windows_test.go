//go:build windows

package pluginhost

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"testing"
)

const integrationPluginID = "subprocess-fixture"

func buildPluginFixtureBinary(t *testing.T) []byte {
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
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build plugin fixture: %v\n%s", err, output)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatalf("read plugin fixture: %v", err)
	}
	return data
}

func buildCrashBinary(t *testing.T) []byte {
	t.Helper()
	dir := t.TempDir()
	source := "package main\n\nimport \"os\"\n\nfunc main() { os.Exit(1) }\n"
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o600); err != nil {
		t.Fatalf("write crash source: %v", err)
	}
	binary := filepath.Join(dir, "crash.exe")
	command := exec.Command("go", "build", "-o", binary, "main.go")
	command.Dir = dir
	command.Env = append(os.Environ(), "GOWORK=off")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build crash binary: %v\n%s", err, output)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatalf("read crash binary: %v", err)
	}
	return data
}

func startIntegrationPlugin(t *testing.T, supervisor *Supervisor, fixture []byte) {
	t.Helper()
	writeBuiltin(t, supervisor, integrationPluginID, "1.0.0", fixture, nil)
	if err := supervisor.ReconcileInstalls(context.Background()); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	if err := supervisor.SetEnabled(context.Background(), integrationPluginID, true); err != nil {
		t.Fatalf("SetEnabled() error = %v", err)
	}
	record, _, err := supervisor.store.GetPlugin(context.Background(), integrationPluginID)
	if err != nil {
		t.Fatalf("GetPlugin() error = %v", err)
	}
	if record.Status != "running" {
		t.Fatalf("status after start = %q (%s)", record.Status, record.LastError)
	}
}

func TestInstallZipRollsBackFailedRunningUpdate(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	t.Cleanup(func() { supervisor.Shutdown(context.Background()) })
	fixture := buildPluginFixtureBinary(t)
	startIntegrationPlugin(t, supervisor, fixture)

	crash := buildCrashBinary(t)
	result, err := installZipBytes(t, supervisor, integrationPluginID,
		pluginZip(t, "", integrationPluginID, "1.1.0", crash, nil))
	var rollback *RollbackError
	if !errors.As(err, &rollback) {
		t.Fatalf("InstallZip() error = %v, want RollbackError", err)
	}
	if !result.RolledBack {
		t.Fatalf("result = %#v", result)
	}
	record, found, err := st.GetPlugin(context.Background(), integrationPluginID)
	if err != nil || !found {
		t.Fatalf("GetPlugin() found = %v, err = %v", found, err)
	}
	if record.SHA256 != hashOf(fixture) {
		t.Fatalf("sha256 after rollback = %s, want builtin %s", record.SHA256, hashOf(fixture))
	}
	if record.Status != "running" {
		t.Fatalf("status after rollback = %q (%s)", record.Status, record.LastError)
	}
	if state := supervisor.InstallState(integrationPluginID); state.Source != "builtin" {
		t.Fatalf("state after rollback = %#v", state)
	}
}

func TestReplaceExecutableRestartsRunningPluginAndReset(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	t.Cleanup(func() { supervisor.Shutdown(context.Background()) })
	fixture := buildPluginFixtureBinary(t)
	startIntegrationPlugin(t, supervisor, fixture)

	// Appending bytes keeps the PE loadable but changes its hash.
	replacement := append(append([]byte(nil), fixture...), '\n')
	result, err := supervisor.ReplaceExecutable(context.Background(), integrationPluginID,
		bytes.NewReader(replacement), int64(len(replacement)))
	if err != nil {
		t.Fatalf("ReplaceExecutable() error = %v", err)
	}
	if !result.Restarted || result.Version != "1.0.0" {
		t.Fatalf("result = %#v", result)
	}
	record, _, err := st.GetPlugin(context.Background(), integrationPluginID)
	if err != nil {
		t.Fatalf("GetPlugin() error = %v", err)
	}
	if record.SHA256 != hashOf(replacement) || record.Status != "running" {
		t.Fatalf("record after exe update = %#v", record)
	}

	reset, err := supervisor.ResetToBuiltin(context.Background(), integrationPluginID)
	if err != nil {
		t.Fatalf("ResetToBuiltin() error = %v", err)
	}
	if !reset.Restarted || reset.SHA256 != hashOf(fixture) {
		t.Fatalf("reset result = %#v", reset)
	}
	record, _, err = st.GetPlugin(context.Background(), integrationPluginID)
	if err != nil {
		t.Fatalf("GetPlugin() error = %v", err)
	}
	if record.SHA256 != hashOf(fixture) || record.Status != "running" {
		t.Fatalf("record after reset = %#v", record)
	}
	if state := supervisor.InstallState(integrationPluginID); state.Source != "builtin" {
		t.Fatalf("state after reset = %#v", state)
	}
}
