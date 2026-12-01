package pluginhost

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSourceTree(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	old := peBytes("old")
	manifest := manifestMap("demo", "1.0.0", "bin/plugin.exe")
	manifest["custom"] = "preserved"
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o700); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o700); err != nil {
		t.Fatalf("mkdir assets: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), marshalJSON(t, manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "plugin.exe"), old, 0o600); err != nil {
		t.Fatalf("write old executable: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "voice.txt"), []byte("voice"), 0o600); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	for _, skipped := range []string{"data", "run", "override", ".tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, skipped), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", skipped, err)
		}
		if err := os.WriteFile(filepath.Join(dir, skipped, "secret.txt"), []byte("skip"), 0o600); err != nil {
			t.Fatalf("write %s: %v", skipped, err)
		}
	}
	return dir, old
}

func TestStageFromExecutableReplacesOnlyBinary(t *testing.T) {
	source, old := writeSourceTree(t)
	dst := stageDir(t)
	replacement := peBytes("new-build")
	result, err := stageFromExecutable(dst, source, bytes.NewReader(replacement), int64(len(replacement)))
	if err != nil {
		t.Fatalf("stageFromExecutable() error = %v", err)
	}
	if result.kind != "exe" {
		t.Fatalf("kind = %q", result.kind)
	}
	if result.sha256 != hashOf(replacement) {
		t.Fatalf("sha256 = %s", result.sha256)
	}
	staged, err := os.ReadFile(filepath.Join(dst, "bin", "plugin.exe"))
	if err != nil || !bytes.Equal(staged, replacement) {
		t.Fatalf("staged executable = %q, err = %v", staged, err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(result.manifestJSON, &manifest); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if manifest["sha256"] != hashOf(replacement) {
		t.Fatalf("manifest sha256 = %v", manifest["sha256"])
	}
	if manifest["custom"] != "preserved" {
		t.Fatalf("custom = %v", manifest["custom"])
	}
	if manifest["version"] != "1.0.0" {
		t.Fatalf("version = %v", manifest["version"])
	}
	if _, err := os.Stat(filepath.Join(dst, "assets", "voice.txt")); err != nil {
		t.Fatalf("asset missing: %v", err)
	}
	for _, skipped := range []string{"data", "run", "override", ".tmp"} {
		if _, err := os.Stat(filepath.Join(dst, skipped)); !os.IsNotExist(err) {
			t.Fatalf("%s should not be copied, stat err = %v", skipped, err)
		}
	}
	current, err := os.ReadFile(filepath.Join(source, "bin", "plugin.exe"))
	if err != nil || !bytes.Equal(current, old) {
		t.Fatalf("source executable was modified: %q, err = %v", current, err)
	}
}

func TestStageFromExecutableRejectsInvalidInput(t *testing.T) {
	source, _ := writeSourceTree(t)
	if _, err := stageFromExecutable(stageDir(t), source, bytes.NewReader(nil), 0); err == nil ||
		!strings.Contains(err.Error(), "为空") {
		t.Fatalf("empty upload error = %v", err)
	}
	notPE := []byte("not a windows executable")
	if _, err := stageFromExecutable(stageDir(t), source, bytes.NewReader(notPE), int64(len(notPE))); err == nil ||
		!strings.Contains(err.Error(), "不是 Windows PE 程序") {
		t.Fatalf("non-PE error = %v", err)
	}
}
