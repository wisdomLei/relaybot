package config

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestValidateBindAddress(t *testing.T) {
	cases := []struct {
		name     string
		value    string
		allowLAN bool
		wantErr  bool
	}{
		{name: "loopback ipv4", value: "127.0.0.1:8090"},
		{name: "loopback ipv6", value: "[::1]:8090"},
		{name: "lan without opt-in", value: "203.0.113.10:8090", wantErr: true},
		{name: "tailscale without opt-in", value: "100.64.0.1:8090", wantErr: true},
		{name: "lan with opt-in", value: "203.0.113.10:8090", allowLAN: true},
		{name: "tailscale with opt-in", value: "100.64.0.1:8090", allowLAN: true},
		{name: "empty host", value: ":8090", wantErr: true},
		{name: "empty host with opt-in", value: ":8090", allowLAN: true, wantErr: true},
		{name: "no port", value: "127.0.0.1", wantErr: true},
		{name: "bad port", value: "127.0.0.1:0", wantErr: true},
		{name: "hostname", value: "localhost:8090", wantErr: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := ValidateBindAddress("RELAYBOT_LISTEN", testCase.value, testCase.allowLAN)
			if testCase.wantErr && err == nil {
				t.Fatalf("%q should be rejected", testCase.value)
			}
			if !testCase.wantErr && err != nil {
				t.Fatalf("%q should be accepted: %v", testCase.value, err)
			}
		})
	}
}

// clearEnv isolates a test from variables the developer's shell or a parent
// process may have set.
func clearEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		EnvConfig,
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
}

func writeConfigFile(t *testing.T, dir, contents string) string {
	t.Helper()
	path := filepath.Join(dir, defaultConfig)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadDefaultsWhenConfigMissing(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	cfg, err := LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if cfg.Root != root {
		t.Fatalf("Root = %q, want %q", cfg.Root, root)
	}
	if cfg.DataDir != filepath.Join(root, "data") {
		t.Fatalf("DataDir = %q", cfg.DataDir)
	}
	if cfg.LogDir != filepath.Join(root, "logs") {
		t.Fatalf("LogDir = %q", cfg.LogDir)
	}
	if cfg.ListenAddr != DefaultListenAddr {
		t.Fatalf("ListenAddr = %q, want %q", cfg.ListenAddr, DefaultListenAddr)
	}
	if cfg.ConfigPath != filepath.Join(root, defaultConfig) {
		t.Fatalf("ConfigPath = %q", cfg.ConfigPath)
	}
}

func TestLoadFileValuesAndRelativeResolution(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	writeConfigFile(t, root, `{"data_dir": "var/data", "log_dir": "var/logs", "listen": "127.0.0.1:8123"}`)

	cfg, err := LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if want := filepath.Join(root, "var", "data"); cfg.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if want := filepath.Join(root, "var", "logs"); cfg.LogDir != want {
		t.Fatalf("LogDir = %q, want %q", cfg.LogDir, want)
	}
	if cfg.ListenAddr != "127.0.0.1:8123" {
		t.Fatalf("ListenAddr = %q", cfg.ListenAddr)
	}
	if cfg.DBPath != filepath.Join(cfg.DataDir, "relaybot.db") {
		t.Fatalf("DBPath = %q", cfg.DBPath)
	}
}

func TestSequenceWindowDefaultsToDefaultWindow(t *testing.T) {
	clearEnv(t)
	cfg, err := LoadWith(LoadOptions{Root: t.TempDir()})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if want := time.Duration(DefaultSequenceWindowMs) * time.Millisecond; cfg.SequenceWindow != want {
		t.Fatalf("SequenceWindow = %v, want %v", cfg.SequenceWindow, want)
	}
}

func TestSequenceWindowFromFileAndEnvOverride(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	writeConfigFile(t, root, `{"sequence_window_ms": 120}`)

	cfg, err := LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if cfg.SequenceWindow != 120*time.Millisecond {
		t.Fatalf("SequenceWindow = %v, want 120ms", cfg.SequenceWindow)
	}

	// The environment outranks the file.
	t.Setenv(EnvSequenceWindowMs, "50")
	cfg, err = LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if cfg.SequenceWindow != 50*time.Millisecond {
		t.Fatalf("SequenceWindow = %v, want env 50ms", cfg.SequenceWindow)
	}

	// Zero is a valid value: it flushes immediately.
	writeConfigFile(t, root, `{"sequence_window_ms": 0}`)
	t.Setenv(EnvSequenceWindowMs, "")
	cfg, err = LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if cfg.SequenceWindow != 0 {
		t.Fatalf("SequenceWindow = %v, want 0", cfg.SequenceWindow)
	}
}

func TestSequenceWindowInvalidValuesFallBackToDefault(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		envValue string
	}{
		{name: "file above cap", file: `{"sequence_window_ms": 501}`},
		{name: "file negative", file: `{"sequence_window_ms": -1}`},
		{name: "file wrong type", file: `{"sequence_window_ms": "fast"}`},
		{name: "env not a number", envValue: "fast"},
		{name: "env above cap", envValue: "501"},
		{name: "env negative", envValue: "-5"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			clearEnv(t)
			root := t.TempDir()
			if testCase.file != "" {
				writeConfigFile(t, root, testCase.file)
			}
			if testCase.envValue != "" {
				t.Setenv(EnvSequenceWindowMs, testCase.envValue)
			}
			cfg, err := LoadWith(LoadOptions{Root: root})
			if err != nil {
				t.Fatalf("LoadWith: %v", err)
			}
			if want := time.Duration(DefaultSequenceWindowMs) * time.Millisecond; cfg.SequenceWindow != want {
				t.Fatalf("SequenceWindow = %v, want default %v", cfg.SequenceWindow, want)
			}
		})
	}
}

func TestEnvOverridesConfigFile(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	writeConfigFile(t, root, `{"data_dir": "file-data", "log_dir": "file-logs", "listen": "127.0.0.1:8123"}`)

	envData := filepath.Join(root, "env-data")
	envLogs := filepath.Join(root, "env-logs")
	t.Setenv("RELAYBOT_DATA_DIR", envData)
	t.Setenv("RELAYBOT_LOG_DIR", envLogs)
	t.Setenv("RELAYBOT_LISTEN", "127.0.0.1:8124")

	cfg, err := LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if cfg.DataDir != envData {
		t.Fatalf("DataDir = %q, want env %q", cfg.DataDir, envData)
	}
	if cfg.LogDir != envLogs {
		t.Fatalf("LogDir = %q, want env %q", cfg.LogDir, envLogs)
	}
	if cfg.ListenAddr != "127.0.0.1:8124" {
		t.Fatalf("ListenAddr = %q, want env value", cfg.ListenAddr)
	}
}

func TestRelativeDataDirResolvesAgainstConfigFileDirectory(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	configDir := filepath.Join(root, "configs")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := writeConfigFile(t, configDir, `{"data_dir": "storage", "log_dir": "records"}`)

	// The config file lives somewhere other than the install root; relative
	// fields must follow that file, not the root.
	cfg, err := LoadWith(LoadOptions{Root: root, ConfigPath: "configs/relaybot.json"})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if cfg.ConfigPath != configPath {
		t.Fatalf("ConfigPath = %q, want %q", cfg.ConfigPath, configPath)
	}
	if want := filepath.Join(configDir, "storage"); cfg.DataDir != want {
		t.Fatalf("DataDir = %q, want %q", cfg.DataDir, want)
	}
	if want := filepath.Join(configDir, "records"); cfg.LogDir != want {
		t.Fatalf("LogDir = %q, want %q", cfg.LogDir, want)
	}
	// Defaults that come from the install root stay there.
	if want := filepath.Join(cfg.DataDir, "packages", "plugins"); cfg.PluginPackagesDir != want {
		t.Fatalf("PluginPackagesDir = %q, want %q", cfg.PluginPackagesDir, want)
	}
	if want := filepath.Join(cfg.DataDir, "packages", "adapters"); cfg.AdapterPackagesDir != want {
		t.Fatalf("AdapterPackagesDir = %q, want %q", cfg.AdapterPackagesDir, want)
	}
	if want := filepath.Join(cfg.DataDir, "adapters"); cfg.AdapterDataDir != want {
		t.Fatalf("AdapterDataDir = %q, want %q", cfg.AdapterDataDir, want)
	}
	if want := filepath.Join(cfg.DataDir, "packages"); cfg.PackageRoot != want {
		t.Fatalf("PackageRoot = %q, want %q", cfg.PackageRoot, want)
	}
}

func TestExplicitMissingConfigFails(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	t.Setenv(EnvConfig, filepath.Join(root, "missing.json"))
	if _, err := LoadWith(LoadOptions{Root: root}); err == nil {
		t.Fatal("an explicitly requested missing config should fail")
	}
}

func TestAutoListenSkipsBusyPorts(t *testing.T) {
	var tried []string
	fake := func(_, address string) (net.Listener, error) {
		tried = append(tried, address)
		if len(tried) < 3 {
			return nil, errors.New("address already in use")
		}
		return &testListener{addr: testAddr(address)}, nil
	}
	listener, ok := scanListen("127.0.0.1", 8090, 8199, fake)
	if !ok {
		t.Fatal("scanListen should find the third port")
	}
	defer func() { _ = listener.Close() }()
	if len(tried) != 3 {
		t.Fatalf("tried %d ports, want 3", len(tried))
	}
	if want := "127.0.0.1:8092"; tried[2] != want {
		t.Fatalf("selected %q, want %q", tried[2], want)
	}
}

func TestScanListenReportsFullRangeBusy(t *testing.T) {
	fake := func(_, _ string) (net.Listener, error) {
		return nil, errors.New("address already in use")
	}
	if _, ok := scanListen("127.0.0.1", 8090, 8191, fake); ok {
		t.Fatal("scanListen should report no free port")
	}
}

func TestAutoListenConfigUsesSentinel(t *testing.T) {
	clearEnv(t)
	root := t.TempDir()
	writeConfigFile(t, root, `{"listen": "auto"}`)
	cfg, err := LoadWith(LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("LoadWith: %v", err)
	}
	if !cfg.UsesAutoListen() {
		t.Fatalf("ListenAddr = %q, want auto sentinel", cfg.ListenAddr)
	}
}

func TestFixedListenBusyReturnsError(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("occupy port: %v", err)
	}
	defer func() { _ = occupied.Close() }()

	cfg := Config{ListenAddr: occupied.Addr().String()}
	if listener, err := cfg.Listen(); err == nil {
		_ = listener.Close()
		t.Fatalf("Listen on busy %s should fail", cfg.ListenAddr)
	}
}

func TestListenAutoBindsLoopback(t *testing.T) {
	listener, err := ListenAuto()
	if err != nil {
		t.Fatalf("ListenAuto: %v", err)
	}
	defer func() { _ = listener.Close() }()
	host, _, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatalf("address %q: %v", listener.Addr(), err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		t.Fatalf("auto listener bound %q, want loopback", host)
	}
}

type testAddr string

func (a testAddr) Network() string { return "tcp" }
func (a testAddr) String() string  { return string(a) }

type testListener struct {
	addr net.Addr
}

func (l *testListener) Accept() (net.Conn, error) { return nil, errors.New("not implemented") }
func (l *testListener) Close() error              { return nil }
func (l *testListener) Addr() net.Addr            { return l.addr }

func TestEnvBool(t *testing.T) {
	for _, value := range []string{"1", "true", "TRUE", "yes", "on"} {
		t.Setenv("RELAYBOT_BIND_LAN", value)
		if !envBool("RELAYBOT_BIND_LAN") {
			t.Fatalf("%q should enable the flag", value)
		}
	}
	for _, value := range []string{"", "0", "false", "off", "maybe"} {
		t.Setenv("RELAYBOT_BIND_LAN", value)
		if envBool("RELAYBOT_BIND_LAN") {
			t.Fatalf("%q should not enable the flag", value)
		}
	}
}
