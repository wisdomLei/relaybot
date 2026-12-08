package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	hostconfig "github.com/wisdomLei/relaybot/internal/config"
)

// TestSaveConfigFilePreservesUnknownFields is the explicit "do not lose user
// data" check: keys written by hand (including nested objects and non-strings)
// must survive a desktop save that updates only data_dir/listen/log_dir.
func TestSaveConfigFilePreservesUnknownFields(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ConfigFileName)
	original := `{
  "listen": "127.0.0.1:8091",
  "data_dir": "mydata",
  "log_dir": "mylogs",
  "theme": "dark",
  "future": {"nested": [1, 2, 3], "enabled": true},
  "count": 7
}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, exists, err := LoadConfigFile(path)
	if err != nil || !exists {
		t.Fatalf("LoadConfigFile = %+v, %v, %v", cfg, exists, err)
	}
	cfg.Listen = "127.0.0.1:8092"
	cfg.DataDir = "other-data"
	if err := SaveConfigFile(path, cfg); err != nil {
		t.Fatalf("SaveConfigFile: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("rewritten config is not a JSON object: %v\n%s", err, raw)
	}
	if fields["theme"] != "dark" {
		t.Fatalf("user key theme lost: %v", fields)
	}
	if fields["count"] != float64(7) {
		t.Fatalf("user key count lost: %v", fields)
	}
	future, ok := fields["future"].(map[string]any)
	if !ok {
		t.Fatalf("nested user key future lost: %v", fields)
	}
	enabled, ok := future["enabled"].(bool)
	if !ok || !enabled {
		t.Fatalf("nested boolean lost: %v", future)
	}
	nested, ok := future["nested"].([]any)
	if !ok || len(nested) != 3 || nested[2] != float64(3) {
		t.Fatalf("nested array lost: %v", future)
	}
	if fields["listen"] != "127.0.0.1:8092" || fields["data_dir"] != "other-data" {
		t.Fatalf("known keys not updated: %v", fields)
	}
	if fields["log_dir"] != "mylogs" {
		t.Fatalf("untouched known key changed: %v", fields["log_dir"])
	}

	// Saving again must still keep the unknown keys (idempotence).
	if err := SaveConfigFile(path, cfg); err != nil {
		t.Fatalf("second SaveConfigFile: %v", err)
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("second rewrite is invalid JSON: %v", err)
	}
	if fields["theme"] != "dark" || fields["future"] == nil {
		t.Fatalf("unknown keys lost on the second save: %v", fields)
	}
}

// TestSaveConfigFileRepairsWrongTypedKnownField keeps the old save tolerance:
// a hand-edited relaybot.json whose known key has the wrong type must still be
// rewritable, and unrelated keys must survive.
func TestSaveConfigFileRepairsWrongTypedKnownField(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ConfigFileName)
	if err := os.WriteFile(path, []byte(`{"listen":5,"theme":"dark"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfigFile(path, Config{}); err != nil {
		t.Fatalf("SaveConfigFile: %v", err)
	}
	cfg, exists, err := LoadConfigFile(path)
	if err != nil || !exists {
		t.Fatalf("LoadConfigFile = %+v, %v, %v", cfg, exists, err)
	}
	if cfg.Listen != DefaultListen || cfg.DataDir != DefaultDataDir || cfg.LogDir != DefaultLogDir {
		t.Fatalf("defaults not written: %+v", cfg)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["theme"] != "dark" {
		t.Fatalf("unknown key lost: %v", fields)
	}
}

// TestInvalidListenSameRejectionAsHost pins the two ends of the listen check
// together: the desktop shell and the host's relaybot.json parser must reject
// the same values with the same message.
func TestInvalidListenSameRejectionAsHost(t *testing.T) {
	for _, listen := range []string{
		"", "8090", "0.0.0.0:8090", "10.0.0.10:8090", "127.0.0.1",
		"127.0.0.1:0", "127.0.0.1:70000", "auto:8090",
	} {
		desktopErr := ValidateListen(listen)
		hostErr := hostconfig.ValidateListenAddress(listen)
		if desktopErr == nil || hostErr == nil {
			t.Fatalf("listen %q: desktop=%v host=%v, want both to reject", listen, desktopErr, hostErr)
		}
		if desktopErr.Error() != hostErr.Error() {
			t.Fatalf("listen %q: desktop says %q, host says %q", listen, desktopErr, hostErr)
		}
	}

	// "localhost" and "auto" stay valid on both sides.
	for _, listen := range []string{"auto", "AUTO", "127.0.0.1:8090", "localhost:8091", "[::1]:8092"} {
		if err := ValidateListen(listen); err != nil {
			t.Errorf("desktop ValidateListen(%q) = %v", listen, err)
		}
		if err := hostconfig.ValidateListenAddress(listen); err != nil {
			t.Errorf("host ValidateListenAddress(%q) = %v", listen, err)
		}
	}
}

// TestLoadConfigRejectsInvalidListenLikeHost compares the full error a user
// sees: both loaders read the same relaybot.json and must produce the same
// message.
func TestLoadConfigRejectsInvalidListenLikeHost(t *testing.T) {
	for _, key := range []string{
		hostconfig.EnvConfig,
		"RELAYBOT_DATA_DIR",
		"RELAYBOT_LISTEN",
		"RELAYBOT_LOG_DIR",
		"RELAYBOT_EXT_LISTEN",
		"RELAYBOT_EXT_ALLOWLIST",
		"RELAYBOT_BIND_LAN",
		"RELAYBOT_SEQUENCE_WINDOW_MS",
	} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	path := filepath.Join(root, ConfigFileName)
	if err := os.WriteFile(path, []byte(`{"listen":"0.0.0.0:8090"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, desktopErr := LoadConfig(root)
	if desktopErr == nil {
		t.Fatal("desktop LoadConfig accepted a non-loopback listen address")
	}
	_, hostErr := hostconfig.LoadWith(hostconfig.LoadOptions{Root: root})
	if hostErr == nil {
		t.Fatal("host LoadWith accepted a non-loopback listen address")
	}
	if desktopErr.Error() != hostErr.Error() {
		t.Fatalf("desktop says %q, host says %q", desktopErr, hostErr)
	}
}

// TestNormalizeSpecResolvesConfigPath pins the --config plumbing: the resolved
// path, the directory relative data paths follow, and the layout handed to the
// rest of the shell.
func TestNormalizeSpecResolvesConfigPath(t *testing.T) {
	root := t.TempDir()
	resolved, closeLog, err := normalizeSpec(Spec{
		Root: root, Executable: filepath.Join(root, "RelayBot.exe"),
		ConfigPath: "configs/custom.json",
		NoTray:     true, NoBrowser: true, Silent: true,
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("normalizeSpec: %v", err)
	}
	defer closeLog()

	wantPath := filepath.Join(root, "configs", "custom.json")
	if resolved.configFile() != wantPath {
		t.Fatalf("configFile = %q, want %q", resolved.configFile(), wantPath)
	}
	if resolved.configDir() != filepath.Join(root, "configs") {
		t.Fatalf("configDir = %q", resolved.configDir())
	}
	layout := resolved.layoutFor(Config{DataDir: "mydata", LogDir: "mylogs", Listen: DefaultListen})
	if layout.Root != root {
		t.Fatalf("layout.Root = %q, want %q", layout.Root, root)
	}
	if layout.ConfigPath != wantPath {
		t.Fatalf("layout.ConfigPath = %q, want %q", layout.ConfigPath, wantPath)
	}
	if layout.DataDir != filepath.Join(root, "configs", "mydata") {
		t.Fatalf("relative data_dir did not follow the config directory: %q", layout.DataDir)
	}
	if layout.LogDir != filepath.Join(root, "configs", "mylogs") {
		t.Fatalf("relative log_dir did not follow the config directory: %q", layout.LogDir)
	}

	// RELAYBOT_CONFIG fills in when no flag is given, and the default stays
	// next to the install root.
	t.Setenv(hostconfig.EnvConfig, "elsewhere/relaybot.json")
	fromEnv, closeEnv, err := normalizeSpec(Spec{Root: root, Executable: filepath.Join(root, "RelayBot.exe"), Logger: discardLogger()})
	if err != nil {
		t.Fatalf("normalizeSpec env: %v", err)
	}
	defer closeEnv()
	if want := filepath.Join(root, "elsewhere", "relaybot.json"); fromEnv.configFile() != want {
		t.Fatalf("env configFile = %q, want %q", fromEnv.configFile(), want)
	}

	t.Setenv(hostconfig.EnvConfig, "")
	fallback, closeFallback, err := normalizeSpec(Spec{Root: root, Executable: filepath.Join(root, "RelayBot.exe"), Logger: discardLogger()})
	if err != nil {
		t.Fatalf("normalizeSpec default: %v", err)
	}
	defer closeFallback()
	if want := filepath.Join(root, ConfigFileName); fallback.configFile() != want {
		t.Fatalf("default configFile = %q, want %q", fallback.configFile(), want)
	}
	if strings.TrimSpace(fallback.configFile()) == "" {
		t.Fatal("empty config path")
	}
}
