package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigDefaultsWhenMissing(t *testing.T) {
	root := t.TempDir()
	cfg, exists, err := LoadConfig(root)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if exists {
		t.Fatal("exists = true, want false")
	}
	if cfg.DataDir != DefaultDataDir || cfg.LogDir != DefaultLogDir || cfg.Listen != DefaultListen {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if _, err := os.Stat(filepath.Join(root, ConfigFileName)); !os.IsNotExist(err) {
		t.Fatalf("LoadConfig created %s", ConfigFileName)
	}
}

func TestSaveConfigRoundTripPreservesUnknownFields(t *testing.T) {
	root := t.TempDir()
	original := `{"listen":"127.0.0.1:8091","data_dir":"mydata","log_dir":"mylogs","theme":"dark"}`
	if err := os.WriteFile(filepath.Join(root, ConfigFileName), []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, exists, err := LoadConfig(root)
	if err != nil || !exists {
		t.Fatalf("LoadConfig = %+v, %v, %v", cfg, exists, err)
	}
	cfg.Listen = "127.0.0.1:8092"
	if err := SaveConfig(root, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ConfigFileName))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("rewritten config is not JSON: %v\n%s", err, raw)
	}
	if fields["theme"] != "dark" {
		t.Fatalf("unknown field lost: %v", fields)
	}
	if fields["listen"] != "127.0.0.1:8092" {
		t.Fatalf("listen not updated: %v", fields["listen"])
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.Contains(entry.Name(), ".tmp-") {
			t.Fatalf("temporary file left behind: %s", entry.Name())
		}
	}
}

func TestSaveConfigNormalizesAndValidates(t *testing.T) {
	root := t.TempDir()
	if err := SaveConfig(root, Config{}); err != nil {
		t.Fatalf("SaveConfig defaults: %v", err)
	}
	cfg, _, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != DefaultDataDir || cfg.LogDir != DefaultLogDir || cfg.Listen != DefaultListen {
		t.Fatalf("defaults not filled: %+v", cfg)
	}
	if err := SaveConfig(root, Config{Listen: "0.0.0.0:8090"}); err == nil {
		t.Fatal("SaveConfig accepted a non-loopback listen address")
	}
}

func TestLayoutAndStorePath(t *testing.T) {
	root := t.TempDir()
	layout := LayoutFor(root, Config{DataDir: "data", LogDir: "logs", Listen: DefaultListen})
	if layout.DataDir != filepath.Join(root, "data") {
		t.Fatalf("DataDir = %s", layout.DataDir)
	}
	if layout.RuntimePath != filepath.Join(root, "data", "runtime.json") {
		t.Fatalf("RuntimePath = %s", layout.RuntimePath)
	}
	if layout.HostLogPath != filepath.Join(root, "logs", "desktop-host.log") {
		t.Fatalf("HostLogPath = %s", layout.HostLogPath)
	}
	if got := StorePath(root, filepath.Join(root, "newdata")); got != "newdata" {
		t.Fatalf("StorePath under root = %q", got)
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if got := StorePath(root, outside); got != outside {
		t.Fatalf("StorePath outside root = %q, want %q", got, outside)
	}
	absolute := filepath.Join(root, "data")
	if got := ResolvePath(root, absolute); got != absolute {
		t.Fatalf("ResolvePath absolute = %q", got)
	}
}

func TestValidateListen(t *testing.T) {
	valid := []string{
		"auto", "AUTO", "127.0.0.1:8090", "localhost:8091", "[::1]:8092",
	}
	for _, listen := range valid {
		if err := ValidateListen(listen); err != nil {
			t.Errorf("ValidateListen(%q) = %v, want nil", listen, err)
		}
	}
	invalid := []string{
		"", "8090", "0.0.0.0:8090", "192.168.1.10:8090", "127.0.0.1", "127.0.0.1:0",
		"127.0.0.1:70000", "auto:8090",
	}
	for _, listen := range invalid {
		if err := ValidateListen(listen); err == nil {
			t.Errorf("ValidateListen(%q) = nil, want error", listen)
		}
	}
}
