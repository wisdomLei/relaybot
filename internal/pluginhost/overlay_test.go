package pluginhost

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"relaybot/internal/domain"
)

func TestReconcileInstallsRegistersBuiltinAndPreservesSettings(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	exe := peBytes("builtin-v1")
	builtinDir := writeBuiltin(t, supervisor, "demo", "1.0.0", exe, map[string]any{
		"keywords": []any{map[string]any{"keyword": "风景", "aliases": []any{"fg", "scene"}}},
	})
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, found, err := st.GetPlugin(ctx, "demo")
	if err != nil || !found {
		t.Fatalf("GetPlugin() found = %v, err = %v", found, err)
	}
	if !record.Builtin || record.Enabled || record.Status != "stopped" {
		t.Fatalf("record = %#v", record)
	}
	if record.InstallDir != builtinDir || record.Executable != filepath.Join(builtinDir, "plugin.exe") {
		t.Fatalf("install paths = %q, %q", record.InstallDir, record.Executable)
	}
	if record.SHA256 != hashOf(exe) {
		t.Fatalf("sha256 = %s", record.SHA256)
	}
	if record.TimeoutSeconds != 15 || record.Concurrency != 4 {
		t.Fatalf("defaults = %d/%d", record.TimeoutSeconds, record.Concurrency)
	}
	keywords, err := st.PluginKeywords(ctx, "demo")
	if err != nil || len(keywords) != 1 {
		t.Fatalf("keywords = %#v, err = %v", keywords, err)
	}
	if keywords[0].Keyword != "风景" || keywords[0].Alias != "fg,scene" {
		t.Fatalf("keyword = %#v", keywords[0])
	}
	history, err := st.PluginVersionHistory(ctx, "demo")
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %#v, err = %v", history, err)
	}

	record.Enabled = true
	record.SortOrder = 7
	record.TimeoutSeconds = 42
	record.Concurrency = 3
	record.DescriptorJSON = `{"metadata":{"id":"demo"}}`
	if err := st.UpsertPlugin(ctx, record); err != nil {
		t.Fatalf("UpsertPlugin() error = %v", err)
	}
	createdAt := record.CreatedAt

	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("second ReconcileInstalls() error = %v", err)
	}
	again, _, err := st.GetPlugin(ctx, "demo")
	if err != nil {
		t.Fatalf("GetPlugin() error = %v", err)
	}
	if !again.Enabled || again.SortOrder != 7 || again.TimeoutSeconds != 42 || again.Concurrency != 3 {
		t.Fatalf("settings were not preserved: %#v", again)
	}
	if again.DescriptorJSON != record.DescriptorJSON {
		t.Fatalf("descriptor was not preserved: %q", again.DescriptorJSON)
	}
	if !again.CreatedAt.Equal(createdAt) {
		t.Fatalf("CreatedAt changed: %v -> %v", createdAt, again.CreatedAt)
	}
	history, err = st.PluginVersionHistory(ctx, "demo")
	if err != nil || len(history) != 1 {
		t.Fatalf("history after second reconcile = %#v, err = %v", history, err)
	}
}

func TestReconcilePrefersUploadedOverlay(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	builtinDir := writeBuiltin(t, supervisor, "demo", "1.0.0", peBytes("builtin"), nil)
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, _, _ := st.GetPlugin(ctx, "demo")
	record.Enabled = false
	record.SortOrder = 9
	if err := st.UpsertPlugin(ctx, record); err != nil {
		t.Fatalf("UpsertPlugin() error = %v", err)
	}

	exe := peBytes("uploaded")
	result, err := installZipBytes(t, supervisor, "demo", pluginZip(t, "", "demo", "2.0.0", exe, nil))
	if err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	if result.Action != "updated" || result.Version != "2.0.0" || result.Restarted {
		t.Fatalf("result = %#v", result)
	}
	record, _, _ = st.GetPlugin(ctx, "demo")
	if record.InstallDir == builtinDir || !strings.Contains(record.InstallDir, "override") {
		t.Fatalf("install dir = %q", record.InstallDir)
	}
	if !record.Builtin || record.Enabled || record.SortOrder != 9 {
		t.Fatalf("record = %#v", record)
	}
	state := supervisor.InstallState("demo")
	if state.Source != "uploaded" || !state.Overridden || !state.HasBuiltin {
		t.Fatalf("state = %#v", state)
	}
	if state.InstallKind != "zip" || state.UploadedAt.IsZero() {
		t.Fatalf("state kind/time = %#v", state)
	}

	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("second ReconcileInstalls() error = %v", err)
	}
	again, _, _ := st.GetPlugin(ctx, "demo")
	if again.InstallDir != record.InstallDir || again.Version != "2.0.0" || again.SortOrder != 9 || again.Enabled {
		t.Fatalf("reconcile reverted the overlay: %#v", again)
	}
}

func TestReconcileFallsBackWhenOverlayIsInvalid(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	builtinDir := writeBuiltin(t, supervisor, "demo", "1.0.0", peBytes("builtin"), nil)
	if err := supervisor.writePointer("demo", installPointer{Version: "missing-version", Kind: "zip"}); err != nil {
		t.Fatalf("writePointer() error = %v", err)
	}
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, found, err := st.GetPlugin(ctx, "demo")
	if err != nil || !found {
		t.Fatalf("GetPlugin() found = %v, err = %v", found, err)
	}
	if record.InstallDir != builtinDir {
		t.Fatalf("install dir = %q, want builtin %q", record.InstallDir, builtinDir)
	}
	state := supervisor.InstallState("demo")
	if state.Source != "builtin" || state.Overridden {
		t.Fatalf("state = %#v", state)
	}
}

func TestReconcileRegistersOverrideOnlyPlugin(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	result, err := installZipBytes(t, supervisor, "", pluginZip(t, "", "solo", "1.0.0", peBytes("solo"), nil))
	if err != nil {
		t.Fatalf("InstallZip() error = %v", err)
	}
	if result.Action != "installed" {
		t.Fatalf("action = %q", result.Action)
	}
	record, found, err := st.GetPlugin(ctx, "solo")
	if err != nil || !found {
		t.Fatalf("GetPlugin() found = %v, err = %v", found, err)
	}
	if record.Builtin || record.Enabled || record.SortOrder != 10 {
		t.Fatalf("record = %#v", record)
	}
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("second ReconcileInstalls() error = %v", err)
	}
	again, found, err := st.GetPlugin(ctx, "solo")
	if err != nil || !found {
		t.Fatalf("GetPlugin() after reconcile found = %v, err = %v", found, err)
	}
	if again.InstallDir != record.InstallDir || again.Version != "1.0.0" || again.Builtin {
		t.Fatalf("record after reconcile = %#v", again)
	}
	if state := supervisor.InstallState("solo"); state.Source != "uploaded" || state.HasBuiltin || state.Overridden {
		t.Fatalf("state = %#v", state)
	}
}

func TestReconcileClearsMissingStatusWhenFilesReturn(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	builtinDir := writeBuiltin(t, supervisor, "demo", "1.0.0", peBytes("builtin"), nil)
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	if err := os.RemoveAll(builtinDir); err != nil {
		t.Fatalf("remove builtin: %v", err)
	}
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, _, _ := st.GetPlugin(ctx, "demo")
	if record.Status != "missing" {
		t.Fatalf("status = %q, want missing", record.Status)
	}
	writeBuiltin(t, supervisor, "demo", "1.0.0", peBytes("builtin"), nil)
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, _, _ = st.GetPlugin(ctx, "demo")
	if record.Status != "stopped" || record.LastError != "" {
		t.Fatalf("record after files returned = %#v", record)
	}
}

func TestReconcileMarksMissingPluginFiles(t *testing.T) {
	supervisor, st := newInstallSupervisor(t)
	ctx := context.Background()
	if err := st.UpsertPlugin(ctx, domain.Plugin{
		ID: "ghost", Name: "Ghost", Version: "1.0.0",
		InstallDir: filepath.Join(t.TempDir(), "gone"), Executable: "gone.exe",
		TimeoutSeconds: 15, Concurrency: 4,
	}); err != nil {
		t.Fatalf("UpsertPlugin() error = %v", err)
	}
	if err := supervisor.ReconcileInstalls(ctx); err != nil {
		t.Fatalf("ReconcileInstalls() error = %v", err)
	}
	record, found, err := st.GetPlugin(ctx, "ghost")
	if err != nil || !found {
		t.Fatalf("GetPlugin() found = %v, err = %v", found, err)
	}
	if record.Status != "missing" || record.LastError != missingPluginError {
		t.Fatalf("record = %#v", record)
	}
}
