package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultListenAddr = "127.0.0.1:8090"

	// AutoListenAddr is the literal value accepted by RELAYBOT_LISTEN, the
	// --config file's "listen" field, and Config.ListenAddr. In this mode the
	// host scans 127.0.0.1:8090..8199 for a free port at bind time.
	AutoListenAddr = "auto"

	// EnvConfig overrides the location of relaybot.json.
	EnvConfig = "RELAYBOT_CONFIG"

	// EnvSequenceWindowMs overrides the per-conversation reorder window in
	// milliseconds. It outranks relaybot.json's sequence_window_ms.
	EnvSequenceWindowMs = "RELAYBOT_SEQUENCE_WINDOW_MS"

	// DefaultSequenceWindowMs is the reorder window used when neither the file
	// nor the environment sets one, or when the configured value is invalid.
	DefaultSequenceWindowMs = 200
	// MaxSequenceWindowMs caps the reorder window: holding a message longer
	// than this would break the "会话内有序" latency promise in
	// docs/extension-protocol.md §6.
	MaxSequenceWindowMs = 500

	autoListenHost = "127.0.0.1"
	autoPortStart  = 8090
	autoPortEnd    = 8199
	defaultConfig  = "relaybot.json"
)

type Config struct {
	Root               string
	ConfigPath         string
	DataDir            string
	DBPath             string
	SecretsDir         string
	LogDir             string
	SetupTokenPath     string
	ExtListenAddr      string
	ExtTokenPath       string
	ExtRemoteAllowlist []string
	ListenAddr         string
	PublicBaseURL      string
	// PluginRunnerURL is the loopback address of the plugin runner (the host
	// binary's --mode=runner). Empty disables start/stop/restart: installed
	// packages stay offline and the panel tells the administrator to start the
	// plugin manually.
	PluginRunnerURL   string
	PluginRunnerToken string
	// PackageRoot holds every installed code package, split by type:
	// <PackageRoot>/plugins/<id>/<version> and
	// <PackageRoot>/adapters/<id>/<version>. One local runner serves both.
	PackageRoot string
	// PluginPackagesDir is <PackageRoot>/plugins. Private plugin data lives in
	// <DataDir>/plugins.
	PluginPackagesDir string
	// AdapterPackagesDir is <PackageRoot>/adapters. Private adapter data lives
	// in <DataDir>/adapters.
	AdapterPackagesDir string
	AdapterDataDir     string
	// BindLAN allows ListenAddr (and the legacy ExtListenAddr) to be a LAN or
	// overlay-network address. It is off by default: the panel and the extension
	// protocol share one listener, so widening the bind address exposes both.
	BindLAN bool
	// SequenceWindow is how long per-conversation sequencing holds a sequenced
	// event so it can be put in order. Load resolves it from
	// RELAYBOT_SEQUENCE_WINDOW_MS, relaybot.json's sequence_window_ms, or
	// DefaultSequenceWindowMs; values outside [0, MaxSequenceWindowMs] fall back
	// to the default. Zero flushes immediately instead of waiting.
	SequenceWindow time.Duration
}

// LoadOptions carries per-process overrides. Zero value reproduces the original
// env-only + install-root behavior.
type LoadOptions struct {
	// ConfigPath is the value of --config. It outranks RELAYBOT_CONFIG. A
	// relative path is resolved against Root (the install root).
	ConfigPath string
	// Root overrides install-root detection. It exists for tests and for
	// embedders that already know their install directory.
	Root string
}

// Load reads configuration using environment variables and the default
// relaybot.json next to the install root.
func Load() (Config, error) {
	return LoadWith(LoadOptions{})
}

// LoadWith reads configuration with the given overrides. Precedence, highest
// first: environment variables, relaybot.json, built-in defaults.
func LoadWith(opts LoadOptions) (Config, error) {
	root, err := resolveRoot(opts.Root)
	if err != nil {
		return Config{}, err
	}
	configPath, explicitConfig := resolveConfigPath(root, opts.ConfigPath)
	fileCfg, err := readFileConfig(configPath, explicitConfig)
	if err != nil {
		return Config{}, err
	}
	// Relative paths inside relaybot.json are anchored at the config file's
	// directory (normally the install root), not at the process working
	// directory.
	configDir := filepath.Dir(configPath)

	dataDir := filepath.Join(root, "data")
	if value := nonEmpty(fileCfg.DataDir); value != "" {
		dataDir = resolveFrom(configDir, value)
	}
	dataDir = envPath("RELAYBOT_DATA_DIR", dataDir)

	logDir := filepath.Join(root, "logs")
	if value := nonEmpty(fileCfg.LogDir); value != "" {
		logDir = resolveFrom(configDir, value)
	}
	// Keep the legacy env behavior: a relative RELAYBOT_LOG_DIR is taken as-is.
	if value := strings.TrimSpace(os.Getenv("RELAYBOT_LOG_DIR")); value != "" {
		logDir = value
	}

	listenAddr := DefaultListenAddr
	if value := nonEmpty(fileCfg.Listen); value != "" {
		listenAddr = value
	}
	listenAddr = envString("RELAYBOT_LISTEN", listenAddr)

	sequenceWindowMs := DefaultSequenceWindowMs
	if len(fileCfg.SequenceWindowMs) > 0 {
		if value, ok := parseSequenceWindow(fileCfg.SequenceWindowMs); ok {
			sequenceWindowMs = value
		} else {
			slog.Warn("ignoring invalid sequence_window_ms in relaybot.json; using the default",
				"value", string(fileCfg.SequenceWindowMs),
				"defaultMs", DefaultSequenceWindowMs, "maxMs", MaxSequenceWindowMs)
		}
	}
	if raw := strings.TrimSpace(os.Getenv(EnvSequenceWindowMs)); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value >= 0 && value <= MaxSequenceWindowMs {
			sequenceWindowMs = value
		} else {
			slog.Warn("ignoring invalid "+EnvSequenceWindowMs+"; using the default",
				"value", raw, "defaultMs", DefaultSequenceWindowMs, "maxMs", MaxSequenceWindowMs)
			sequenceWindowMs = DefaultSequenceWindowMs
		}
	}

	cfg := Config{
		Root:               root,
		ConfigPath:         configPath,
		DataDir:            dataDir,
		DBPath:             filepath.Join(dataDir, "relaybot.db"),
		SecretsDir:         filepath.Join(dataDir, "secrets"),
		LogDir:             logDir,
		SetupTokenPath:     filepath.Join(dataDir, "setup-token.txt"),
		ExtListenAddr:      envString("RELAYBOT_EXT_LISTEN", ""),
		ExtTokenPath:       filepath.Join(dataDir, "secrets", "extension.token"),
		ExtRemoteAllowlist: splitList(os.Getenv("RELAYBOT_EXT_ALLOWLIST")),
		ListenAddr:         listenAddr,
		PublicBaseURL:      strings.TrimRight(os.Getenv("RELAYBOT_PUBLIC_URL"), "/"),
		BindLAN:            envBool("RELAYBOT_BIND_LAN"),
		PluginRunnerURL:    strings.TrimRight(envString("RELAYBOT_PLUGIN_RUNNER_URL", ""), "/"),
		PluginRunnerToken:  os.Getenv("RELAYBOT_PLUGIN_RUNNER_TOKEN"),
		PackageRoot:        filepath.Join(dataDir, "packages"),
		PluginPackagesDir:  filepath.Join(dataDir, "packages", "plugins"),
		AdapterPackagesDir: filepath.Join(dataDir, "packages", "adapters"),
		AdapterDataDir:     filepath.Join(dataDir, "adapters"),
		SequenceWindow:     time.Duration(sequenceWindowMs) * time.Millisecond,
	}
	if !cfg.UsesAutoListen() {
		if err := ValidateBindAddress("RELAYBOT_LISTEN", cfg.ListenAddr, cfg.BindLAN); err != nil {
			return Config{}, err
		}
	}
	if cfg.ExtListenAddr != "" {
		if err := ValidateBindAddress("RELAYBOT_EXT_LISTEN", cfg.ExtListenAddr, cfg.BindLAN); err != nil {
			return Config{}, err
		}
	}
	for _, directory := range []string{
		cfg.DataDir, cfg.SecretsDir, cfg.LogDir,
		cfg.PackageRoot, cfg.PluginPackagesDir, cfg.AdapterPackagesDir, cfg.AdapterDataDir,
	} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return Config{}, fmt.Errorf("create %s: %w", directory, err)
		}
	}
	if cfg.BindLAN {
		slog.Warn("panel and extension protocol are bound beyond loopback",
			"listen", cfg.ListenAddr,
			"risk", "the admin panel login and the extension bootstrap token are reachable from the network")
	}
	return cfg, nil
}

// UsesAutoListen reports whether the configured panel address is the "auto"
// sentinel rather than a concrete host:port.
func (c Config) UsesAutoListen() bool {
	return strings.EqualFold(strings.TrimSpace(c.ListenAddr), AutoListenAddr)
}

// Listen binds the panel listener. For a concrete address a busy port is
// returned as a clear error; for "auto" the loopback 8090..8199 range is
// scanned first and 127.0.0.1:0 is used if every port is taken.
func (c Config) Listen() (net.Listener, error) {
	if c.UsesAutoListen() {
		return ListenAuto()
	}
	listener, err := net.Listen("tcp", c.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w (stop the process using that port or set RELAYBOT_LISTEN=auto)", c.ListenAddr, err)
	}
	return listener, nil
}

// ListenAuto implements the auto bind scan. The caller owns the listener.
func ListenAuto() (net.Listener, error) {
	if listener, ok := scanListen(autoListenHost, autoPortStart, autoPortEnd, net.Listen); ok {
		return listener, nil
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(autoListenHost, "0"))
	if err != nil {
		return nil, fmt.Errorf("listen auto: %w", err)
	}
	return listener, nil
}

// scanListen tries every port in [start, end] and returns the first successful
// listener. It is split out so tests can drive the selection logic with a fake
// bind function.
func scanListen(host string, start, end int, listen func(network, address string) (net.Listener, error)) (net.Listener, bool) {
	for port := start; port <= end; port++ {
		listener, err := listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err == nil {
			return listener, true
		}
	}
	return nil, false
}

func resolveRoot(override string) (string, error) {
	if value := strings.TrimSpace(override); value != "" {
		absolute, err := filepath.Abs(value)
		if err != nil {
			return "", fmt.Errorf("resolve root %s: %w", value, err)
		}
		return filepath.Clean(absolute), nil
	}
	workingDir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve working directory: %w", err)
	}
	// Running from the source tree: keep the working directory. Otherwise the
	// binary sits in the install root, so use its directory. This replaces the
	// old checks for a "dist" basename and a "core" sibling.
	if info, statErr := os.Stat(filepath.Join(workingDir, "go.mod")); statErr == nil && !info.IsDir() {
		return workingDir, nil
	}
	if executable, exeErr := os.Executable(); exeErr == nil {
		return filepath.Dir(executable), nil
	}
	return workingDir, nil
}

// resolveConfigPath returns the config path and whether it was explicitly
// requested (flag or env). Explicit missing files are errors; the default
// missing file just means "use defaults".
func resolveConfigPath(root, flagPath string) (string, bool) {
	candidate := strings.TrimSpace(flagPath)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv(EnvConfig))
	}
	if candidate == "" {
		return filepath.Join(root, defaultConfig), false
	}
	if !filepath.IsAbs(candidate) {
		// Relative overrides are anchored at the install root so the result
		// does not depend on the process working directory.
		candidate = filepath.Join(root, candidate)
	}
	return filepath.Clean(candidate), true
}

type fileConfig struct {
	DataDir *string `json:"data_dir"`
	Listen  *string `json:"listen"`
	LogDir  *string `json:"log_dir"`
	// SequenceWindowMs is kept raw so a wrong type falls back to the default
	// with a warning instead of failing the whole config file.
	SequenceWindowMs json.RawMessage `json:"sequence_window_ms"`
}

// parseSequenceWindow accepts a whole number of milliseconds in
// [0, MaxSequenceWindowMs]. Anything else is invalid and the caller falls back
// to DefaultSequenceWindowMs.
func parseSequenceWindow(raw json.RawMessage) (int, bool) {
	var value int
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	if value < 0 || value > MaxSequenceWindowMs {
		return 0, false
	}
	return value, true
}

func readFileConfig(path string, required bool) (fileConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && !required {
			return fileConfig{}, nil
		}
		return fileConfig{}, fmt.Errorf("read config %s: %w", path, err)
	}
	var parsed fileConfig
	if err := json.Unmarshal(data, &parsed); err != nil {
		return fileConfig{}, fmt.Errorf("parse config %s: %w", path, err)
	}
	return parsed, nil
}

func nonEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func resolveFrom(base, value string) string {
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return filepath.Clean(filepath.Join(base, value))
}

// ValidateLoopbackAddress keeps the strict loopback check for callers that must
// never be reachable from the network.
func ValidateLoopbackAddress(name, value string) error {
	host, _, err := splitAddress(name, value)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s must use a loopback address, got %q", name, host)
	}
	return nil
}

// ValidateBindAddress checks a listen address. Without allowLAN the address
// must be loopback; with it, any routable address on this host is accepted so
// the host can be reached over a LAN or an overlay network such as Tailscale.
func ValidateBindAddress(name, value string, allowLAN bool) error {
	host, _, err := splitAddress(name, value)
	if err != nil {
		return err
	}
	if allowLAN {
		return nil
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s must use a loopback address, got %q (set RELAYBOT_BIND_LAN=1 to allow a LAN or overlay address)", name, host)
	}
	return nil
}

func splitAddress(name, value string) (string, string, error) {
	host, port, err := net.SplitHostPort(strings.TrimSpace(value))
	if err != nil {
		return "", "", fmt.Errorf("%s must be host:port: %w", name, err)
	}
	if host == "" {
		return "", "", fmt.Errorf("%s must bind explicitly to an address; an empty host listens on every interface", name)
	}
	if port == "" {
		return "", "", fmt.Errorf("%s is missing a port", name)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return "", "", fmt.Errorf("%s has an invalid port", name)
	}
	return strings.Trim(host, "[]"), port, nil
}

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

func envPath(key, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		return value
	}
	return absolute
}

func splitList(value string) []string {
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if item := strings.TrimSpace(part); item != "" {
			result = append(result, item)
		}
	}
	return result
}
