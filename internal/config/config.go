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

	// ConfigFileName is relaybot.json, which the host and the desktop shell
	// both read next to the install root.
	ConfigFileName = "relaybot.json"

	// DefaultDataDir and DefaultLogDir are relaybot.json's default values for
	// data_dir and log_dir. Both are resolved against the config file's
	// directory when no override applies.
	DefaultDataDir = "data"
	DefaultLogDir  = "logs"

	// MinPort and MaxPort bound the panel listen port everywhere it is
	// validated or typed in.
	MinPort = 1
	MaxPort = 65535

	// EnvConfig overrides the location of relaybot.json.
	EnvConfig = "RELAYBOT_CONFIG"

	// EnvSequenceWindowMs overrides the per-conversation reorder window in
	// milliseconds. It outranks relaybot.json's sequence_window_ms.
	EnvSequenceWindowMs = "RELAYBOT_SEQUENCE_WINDOW_MS"

	// EnvCrossPluginDeny is the stage-2 rollback switch. Default true: a plugin
	// may only call another plugin's tool after an administrator grants it.
	// RELAYBOT_CROSS_PLUGIN_DENY=0|false restores the old behavior for the whole
	// process; grants stay stored and apply again when the switch is back on.
	EnvCrossPluginDeny = "RELAYBOT_CROSS_PLUGIN_DENY"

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

	defaultConfig = ConfigFileName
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
	CTLTokenPath       string // token for the loopback /ctl/v1 API; generated on first start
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
	// CrossPluginDeny is the stage-2 default-deny rule for plugin-to-plugin
	// tool calls. It defaults to true and is switched off only by
	// RELAYBOT_CROSS_PLUGIN_DENY=0|false (one-process rollback).
	CrossPluginDeny bool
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
	document, _, err := ReadFileDocument(configPath, explicitConfig)
	if err != nil {
		return Config{}, err
	}
	fileCfg := document.Values
	// Relative paths inside relaybot.json are anchored at the config file's
	// directory (normally the install root), not at the process working
	// directory.
	configDir := filepath.Dir(configPath)

	dataDir := filepath.Join(root, DefaultDataDir)
	if value := nonEmpty(fileCfg.DataDir); value != "" {
		dataDir = resolveFrom(configDir, value)
	}
	dataDir = envPath("RELAYBOT_DATA_DIR", dataDir)

	logDir := filepath.Join(root, DefaultLogDir)
	if value := nonEmpty(fileCfg.LogDir); value != "" {
		logDir = resolveFrom(configDir, value)
	}
	// Keep the legacy env behavior: a relative RELAYBOT_LOG_DIR is taken as-is.
	if value := strings.TrimSpace(os.Getenv("RELAYBOT_LOG_DIR")); value != "" {
		logDir = value
	}

	listenAddr := DefaultListenAddr
	listenFromEnv := false
	if value := nonEmpty(fileCfg.Listen); value != "" {
		listenAddr = value
	}
	if value := strings.TrimSpace(os.Getenv("RELAYBOT_LISTEN")); value != "" {
		listenAddr = value
		listenFromEnv = true
	}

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
		CTLTokenPath:       filepath.Join(dataDir, "secrets", "ctl.token"),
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
		CrossPluginDeny:    crossPluginDenyEnabled(),
	}
	if !cfg.UsesAutoListen() {
		var err error
		if listenFromEnv {
			// RELAYBOT_LISTEN keeps the environment's own rules: no
			// hostnames, and LAN addresses only with RELAYBOT_BIND_LAN.
			err = ValidateBindAddress("RELAYBOT_LISTEN", cfg.ListenAddr, cfg.BindLAN)
		} else {
			// relaybot.json shares its listen rule with the desktop shell.
			err = validateListenAddress(cfg.ListenAddr, cfg.BindLAN)
			if err != nil {
				err = fmt.Errorf("%s: %w", configPath, err)
			}
		}
		if err != nil {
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
	return IsAutoListen(c.ListenAddr)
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

// FileConfig is relaybot.json's known keys. A nil pointer means the key was
// absent, which stays distinct from a present empty string. SequenceWindowMs
// is kept raw so a wrong type falls back to the default with a warning instead
// of failing the whole config file.
type FileConfig struct {
	DataDir          *string         `json:"data_dir"`
	Listen           *string         `json:"listen"`
	LogDir           *string         `json:"log_dir"`
	SequenceWindowMs json.RawMessage `json:"sequence_window_ms"`
}

// FileDocument is one relaybot.json: the decoded known values plus the raw
// top-level JSON object. Callers that rewrite the file (the desktop shell) pass
// the document back to WriteFileDocument so keys this build does not know about
// survive.
type FileDocument struct {
	Path   string
	Raw    map[string]json.RawMessage
	Values FileConfig
}

// ErrMalformedFile marks a relaybot.json that exists but is not valid JSON.
var ErrMalformedFile = errors.New("malformed relaybot.json")

// MalformedFileError reports a relaybot.json that exists but cannot be parsed.
// It matches ErrMalformedFile so a caller that rewrites the file can choose to
// replace it, while a loader still reports the failure.
type MalformedFileError struct {
	Path string
	Err  error
}

func (e *MalformedFileError) Error() string {
	return fmt.Sprintf("parse config %s: %v", e.Path, e.Err)
}

func (e *MalformedFileError) Unwrap() error { return e.Err }

func (e *MalformedFileError) Is(target error) bool { return target == ErrMalformedFile }

// ReadFileDocument reads path. With required=false a missing file is not an
// error: it yields an empty document and exists=false. Raw is the file's
// top-level JSON object (nil when the file is missing); keeping it is what
// preserves unknown keys across a desktop rewrite.
func ReadFileDocument(path string, required bool) (FileDocument, bool, error) {
	raw, exists, err := ReadRawDocument(path, required)
	if err != nil {
		return FileDocument{}, exists, err
	}
	values := FileConfig{}
	for key, target := range map[string]**string{
		"data_dir": &values.DataDir,
		"listen":   &values.Listen,
		"log_dir":  &values.LogDir,
	} {
		encoded, ok := raw[key]
		if !ok {
			continue
		}
		var value string
		if err := json.Unmarshal(encoded, &value); err != nil {
			return FileDocument{}, true, fmt.Errorf("%s: field %q must be a string: %w", path, key, err)
		}
		*target = &value
	}
	if encoded, ok := raw["sequence_window_ms"]; ok {
		values.SequenceWindowMs = encoded
	}
	return FileDocument{Path: path, Raw: raw, Values: values}, exists, nil
}

// ReadRawDocument reads only relaybot.json's top-level JSON object. The known
// fields are not decoded, so a known field holding the wrong type does not
// block a caller that is about to overwrite it. Missing files yield a nil map
// unless required.
func ReadRawDocument(path string, required bool) (map[string]json.RawMessage, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && !required {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("read config %s: %w", path, err)
	}
	raw := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, true, &MalformedFileError{Path: path, Err: err}
	}
	return raw, true, nil
}

// WriteFileDocument replaces doc.Path with doc.Raw updated by the non-nil
// values. Every other key already in the document is written back unchanged,
// so a hand-written key the current build does not know about is not lost. The
// write is atomic: a temporary file in the same directory is renamed into
// place.
func WriteFileDocument(doc FileDocument, values FileConfig) error {
	path := doc.Path
	fields := doc.Raw
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	for key, value := range map[string]*string{
		"data_dir": values.DataDir,
		"listen":   values.Listen,
		"log_dir":  values.LogDir,
	} {
		if value == nil {
			continue
		}
		encoded, err := json.Marshal(*value)
		if err != nil {
			return fmt.Errorf("encode %s: %w", path, err)
		}
		fields[key] = encoded
	}
	data, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("encode %s: %w", path, err)
	}
	data = append(data, '\n')
	return writeFileAtomic(path, data, 0o600)
}

// writeFileAtomic replaces path using a temporary file in the same directory
// and a rename. On Windows os.Rename uses MOVEFILE_REPLACE_EXISTING, so an
// existing destination is replaced.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("create temporary file for %s: %w", path, err)
	}
	tempName := temp.Name()
	defer func() {
		// Best effort: if the rename succeeded the file no longer exists.
		_ = os.Remove(tempName)
	}()
	if err := temp.Chmod(perm); err != nil {
		_ = temp.Close()
		return fmt.Errorf("set permissions on %s: %w", tempName, err)
	}
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write %s: %w", tempName, err)
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("sync %s: %w", tempName, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tempName, err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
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

// IsAutoListen reports whether value asks the host to pick a free port.
func IsAutoListen(value string) bool {
	return strings.EqualFold(strings.TrimSpace(value), AutoListenAddr)
}

// ValidateListenAddress validates relaybot.json's listen value: the "auto"
// sentinel or an explicit host:port. Unless allowLAN is set the host must be a
// loopback address; "localhost" counts as loopback. The desktop shell uses the
// same rule, so both sides reject the same values with the same message.
func ValidateListenAddress(value string) error {
	return validateListenAddress(value, false)
}

func validateListenAddress(value string, allowLAN bool) error {
	return validateListen(listenRules{
		name: "listen", allowAuto: true, allowHostname: true, allowLAN: allowLAN,
	}, value)
}

// ValidateBindAddress checks a listen address from the environment. Without
// allowLAN the address must be loopback; with it, any routable address on this
// host is accepted so the host can be reached over a LAN or an overlay network
// such as Tailscale.
func ValidateBindAddress(name, value string, allowLAN bool) error {
	return validateListen(listenRules{
		name: name, allowLAN: allowLAN,
		loopbackHint: " (set RELAYBOT_BIND_LAN=1 to allow a LAN or overlay address)",
	}, value)
}

// ValidateLoopbackAddress keeps the strict loopback check for callers that must
// never be reachable from the network.
func ValidateLoopbackAddress(name, value string) error {
	return validateListen(listenRules{name: name}, value)
}

// listenRules parameterizes the one listen-address check. The exported
// validators above are the supported policies; new callers should use those.
type listenRules struct {
	name          string
	allowAuto     bool
	allowLAN      bool
	allowHostname bool
	loopbackHint  string
}

func validateListen(rules listenRules, value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("%s must not be empty", rules.name)
	}
	if IsAutoListen(value) {
		if rules.allowAuto {
			return nil
		}
		return fmt.Errorf("%s %q is only valid where the host picks the port", rules.name, value)
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return fmt.Errorf("%s %q must be host:port: %w", rules.name, value, err)
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return fmt.Errorf("%s %q must name a loopback address, not every interface", rules.name, value)
	}
	if !rules.allowLAN && !isLoopbackHost(host, rules.allowHostname) {
		return fmt.Errorf("%s %q must use a loopback address%s", rules.name, value, rules.loopbackHint)
	}
	number, err := strconv.Atoi(port)
	if err != nil || !portInRange(number) {
		return fmt.Errorf("%s %q has an invalid port", rules.name, value)
	}
	return nil
}

func isLoopbackHost(host string, allowHostname bool) bool {
	if allowHostname && strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func portInRange(port int) bool {
	return port >= MinPort && port <= MaxPort
}

// ValidatePort checks the TCP port range shared by relaybot.json, the desktop
// shell, and the bootstrap/settings pages.
func ValidatePort(port int) error {
	if !portInRange(port) {
		return fmt.Errorf("port %d is outside %d-%d", port, MinPort, MaxPort)
	}
	return nil
}

// ListenPort returns the numeric port of an explicit listen address.
func ListenPort(value string) (int, error) {
	if IsAutoListen(value) {
		return 0, errors.New("listen is auto; the port is chosen by the host")
	}
	if err := ValidateListenAddress(value); err != nil {
		return 0, err
	}
	_, port, err := net.SplitHostPort(strings.TrimSpace(value))
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(port)
}

// ListenFromPort builds a loopback listen address from a port number.
func ListenFromPort(port int) (string, error) {
	if err := ValidatePort(port); err != nil {
		return "", err
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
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

// crossPluginDenyEnabled defaults to true: only an explicit false-like value
// disables the stage-2 rule. An unset or unrecognized value keeps the safe
// default.
func crossPluginDenyEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvCrossPluginDeny))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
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
