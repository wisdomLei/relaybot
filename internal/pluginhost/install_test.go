package pluginhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallZipNewPluginIsDisabled(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	exe := peBytes("solo-v1")
	result, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "solo", "1.0.0", exe, nil))
	if err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	if result.Action != "installed" || result.PluginID != "solo" || result.Restarted || result.RolledBack {
		t.Fatalf("result = %#v", result)
	}
	record, found, err := st.GetPlugin(ctx, "solo")
	if err != nil || !found {
		t.Fatalf("GetPlugin() found = %v, err = %v", found, err)
	}
	if record.Enabled || record.Builtin || record.Version != "1.0.0" || record.SHA256 != hashOf(exe) {
		t.Fatalf("record = %#v", record)
	}
	state := supervisor.InstallState("solo")
	if state.Source != "uploaded" || state.HasBuiltin || state.InstallKind != "zip" {
		t.Fatalf("state = %#v", state)
	}
}

func TestInstallZipPreservesAdminSettings(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	writeBuiltin(t, supervisor, "demo", "1.0.0", peBytes("builtin"), nil)
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, _, _ := st.GetPlugin(ctx, "demo")
	record.Enabled = false
	record.SortOrder = 7
	record.TimeoutSeconds = 42
	record.Concurrency = 3
	if err := st.UpsertPlugin(ctx, record); err != nil {
		t.Fatalf("UpsertPlugin() error = %v", err)
	}
	exe := peBytes("uploaded-v2")
	result, err := installZipBytes(t, supervisor, "demo", pluginZip(t, "", "demo", "2.0.0", exe, nil))
	if err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	if result.Action != "updated" || result.Version != "2.0.0" || result.Restarted {
		t.Fatalf("result = %#v", result)
	}
	updated, _, _ := st.GetPlugin(ctx, "demo")
	if updated.Enabled || updated.SortOrder != 7 || updated.TimeoutSeconds != 42 || updated.Concurrency != 3 {
		t.Fatalf("settings not preserved: %#v", updated)
	}
	if updated.DescriptorJSON != "" {
		t.Fatalf("descriptor should be cleared: %q", updated.DescriptorJSON)
	}
	if updated.Version != "2.0.0" || updated.SHA256 != hashOf(exe) {
		t.Fatalf("version/sha = %s/%s", updated.Version, updated.SHA256)
	}
}

func TestReplaceExecutableUpdatesBinaryAndManifest(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	first := peBytes("first")
	if _, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "demo", "1.0.0", first, map[string]any{"custom": "keep"})); err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	before, _, _ := st.GetPlugin(ctx, "demo")

	replacement := peBytes("second-build")
	result, err := supervisor.ReplaceExecutable(ctx, "demo", bytes.NewReader(replacement), int64(len(replacement)))
	if err != nil {
		t.Fatalf("ReplaceExecutable() error = %v", err)
	}
	if result.Action != "updated" || result.Version != "1.0.0" || result.SHA256 != hashOf(replacement) {
		t.Fatalf("result = %#v", result)
	}
	after, _, _ := st.GetPlugin(ctx, "demo")
	if after.InstallDir == before.InstallDir {
		t.Fatalf("executable was replaced in place: %q", after.InstallDir)
	}
	if after.Version != "1.0.0" || after.SHA256 != hashOf(replacement) {
		t.Fatalf("record = %#v", after)
	}
	onDisk, err := os.ReadFile(filepath.Join(after.InstallDir, "plugin.exe"))
	if err != nil || !bytes.Equal(onDisk, replacement) {
		t.Fatalf("installed executable = %q, err = %v", onDisk, err)
	}
	raw, err := os.ReadFile(filepath.Join(after.InstallDir, "plugin.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest["sha256"] != hashOf(replacement) || manifest["custom"] != "keep" {
		t.Fatalf("manifest = %#v", manifest)
	}
	versions, err := os.ReadDir(supervisor.overrideVersionsDir("demo"))
	if err != nil || len(versions) != 2 {
		t.Fatalf("overlay versions = %d, err = %v", len(versions), err)
	}
}

func TestResetToBuiltinRestoresPackagedFiles(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	builtinExe := peBytes("builtin")
	builtinDir := writeBuiltin(t, supervisor, "demo", "1.0.0", builtinExe, nil)
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, _, _ := st.GetPlugin(ctx, "demo")
	record.Enabled = false
	record.SortOrder = 5
	if err := st.UpsertPlugin(ctx, record); err != nil {
		t.Fatalf("UpsertPlugin() error = %v", err)
	}
	if _, err := installZipBytes(t, supervisor, "demo", pluginZip(t, "", "demo", "2.0.0", peBytes("uploaded"), nil)); err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	result, err := supervisor.ResetToBuiltin(ctx, "demo")
	if err != nil {
		t.Fatalf("ResetToBuiltin() error = %v", err)
	}
	if result.Action != "reset" || result.Version != "1.0.0" || result.SHA256 != hashOf(builtinExe) || result.Restarted {
		t.Fatalf("result = %#v", result)
	}
	after, _, _ := st.GetPlugin(ctx, "demo")
	if after.InstallDir != builtinDir || !after.Builtin || after.Enabled || after.SortOrder != 5 {
		t.Fatalf("record = %#v", after)
	}
	if after.SHA256 != hashOf(builtinExe) {
		t.Fatalf("sha256 = %s", after.SHA256)
	}
	if _, had, err := supervisor.readPointer("demo"); err != nil || had {
		t.Fatalf("pointer still present: had = %v, err = %v", had, err)
	}
	state := supervisor.InstallState("demo")
	if state.Source != "builtin" || state.Overridden {
		t.Fatalf("state = %#v", state)
	}
}

func TestInstallErrors(t *testing.T) {
	supervisor, _ := newInstallSupervisor(t)
	ctx := context.Background()

	if _, err := supervisor.InstallZip(ctx, "bad id", bytes.NewReader([]byte("x")), 1); err == nil ||
		!strings.Contains(err.Error(), "插件 ID 无效") {
		t.Fatalf("invalid expect id error = %v", err)
	}
	if _, err := supervisor.InstallZip(ctx, "", bytes.NewReader(nil), 0); err == nil ||
		!strings.Contains(err.Error(), "为空") {
		t.Fatalf("empty upload error = %v", err)
	}
	if _, err := supervisor.ReplaceExecutable(ctx, "missing", bytes.NewReader(nil), 0); !errors.Is(err, ErrPluginNotFound) {
		t.Fatalf("missing plugin error = %v", err)
	}
	if _, err := supervisor.ResetToBuiltin(ctx, "missing"); !errors.Is(err, ErrPluginNotFound) {
		t.Fatalf("missing reset error = %v", err)
	}

	writeBuiltin(t, supervisor, "demo", "1.0.0", peBytes("builtin"), nil)
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	if _, err := supervisor.ResetToBuiltin(ctx, "demo"); err == nil ||
		!strings.Contains(err.Error(), "没有上传覆盖") {
		t.Fatalf("reset without overlay error = %v", err)
	}
	if _, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "solo", "1.0.0", peBytes("solo"), nil)); err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	if _, err := supervisor.ResetToBuiltin(ctx, "solo"); !errors.Is(err, ErrNoBuiltin) {
		t.Fatalf("reset uploaded-only plugin error = %v", err)
	}
}

func TestInstallZipEnforcesPluginLimit(t *testing.T) {
	supervisor, _ := newInstallSupervisor(t)
	ctx := context.Background()
	if _, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "one", "1.0.0", peBytes("one"), nil)); err != nil {
		t.Fatalf("first InstallZip() error = %v", err)
	}
	supervisor.cfg.HardMaxPlugins = 1
	_, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "two", "1.0.0", peBytes("two"), nil))
	if err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("second InstallZip() error = %v", err)
	}
	if _, found, _ := supervisor.store.GetPlugin(ctx, "two"); found {
		t.Fatal("rejected plugin was persisted")
	}
}

func TestInstallZipRejectsDevBridgeAttachedPlugin(t *testing.T) {
	supervisor, _ := newInstallSupervisor(t)
	supervisor.remote = &fakeRemote{attached: map[string]bool{"demo": true}}
	_, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "demo", "1.0.0", peBytes("demo"), nil))
	if err == nil || !strings.Contains(err.Error(), "开发桥") {
		t.Fatalf("InstallZip() error = %v", err)
	}
}
