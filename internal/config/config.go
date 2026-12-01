package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const DefaultListenAddr = "127.0.0.1:8090"

type Config struct {
	Root                string
	DataDir             string
	DBPath              string
	PluginsDir          string
	BuiltinPluginsDir   string
	SecretsDir          string
	LogDir              string
	SetupTokenPath      string
	DevTokenPath        string
	DevBridgeAddr       string
	DevPluginsAllowlist []string
	ExtListenAddr       string
	ExtTokenPath        string
	ExtRemoteAllowlist  []string
	ToolsFile           string
	ListenAddr          string
	PublicBaseURL       string
	MaxEnabledPlugins   int
	HardMaxPlugins      int
	PluginMemoryLimit   uint64
	DefaultConcurrency  int
	DefaultTimeout      int
	// PluginIdleTimeout stops a plugin process after this many seconds without
	// calls. The next call starts it again on demand. Zero disables this.
	PluginIdleTimeout int
}

func Load() (Config, error) {
	root, err := os.Getwd()
	if err != nil {
		return Config{}, fmt.Errorf("resolve working directory: %w", err)
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		// 源码目录里有 go.mod；dist 目录里有已构建的 relaybot.exe 和 core\。
		// 两个都不是时（例如 go run 的临时目录），沿用当前工作目录。
		if _, statErr := os.Stat(filepath.Join(root, "go.mod")); statErr != nil &&
			filepath.Base(root) != "dist" {
			if _, distErr := os.Stat(filepath.Join(exeDir, "core")); distErr == nil {
				root = exeDir
			}
		}
	}

	dataDir := envPath("RELAYBOT_DATA_DIR", filepath.Join(root, "data"))
	logDir := os.Getenv("RELAYBOT_LOG_DIR")
	if strings.TrimSpace(logDir) == "" {
		logDir = filepath.Join(root, "logs")
	}
	cfg := Config{
		Root:                root,
		DataDir:             dataDir,
		DBPath:              filepath.Join(dataDir, "relaybot.db"),
		PluginsDir:          filepath.Join(dataDir, "plugins"),
		BuiltinPluginsDir:   envPath("RELAYBOT_BUILTIN_PLUGINS_DIR", filepath.Join(root, "plugins")),
		SecretsDir:          filepath.Join(dataDir, "secrets"),
		LogDir:              logDir,
		SetupTokenPath:      filepath.Join(dataDir, "setup-token.txt"),
		DevTokenPath:        filepath.Join(dataDir, "secrets", "dev-bridge.token"),
		DevBridgeAddr:       envString("RELAYBOT_DEV_BRIDGE", ""),
		DevPluginsAllowlist: splitList(os.Getenv("RELAYBOT_DEV_PLUGINS")),
		ExtListenAddr:       envString("RELAYBOT_EXT_LISTEN", ""),
		ExtTokenPath:        filepath.Join(dataDir, "secrets", "extension.token"),
		ExtRemoteAllowlist:  splitList(os.Getenv("RELAYBOT_EXT_ALLOWLIST")),
		ToolsFile:           envPath("RELAYBOT_TOOLS_FILE", filepath.Join(dataDir, "tool-plugins.json")),
		ListenAddr:          envString("RELAYBOT_LISTEN", DefaultListenAddr),
		PublicBaseURL:       strings.TrimRight(os.Getenv("RELAYBOT_PUBLIC_URL"), "/"),
		MaxEnabledPlugins:   10,
		HardMaxPlugins:      20,
		PluginMemoryLimit:   256 << 20,
		DefaultConcurrency:  envInt("RELAYBOT_PLUGIN_CONCURRENCY", 4),
		DefaultTimeout:      envInt("RELAYBOT_PLUGIN_TIMEOUT", 15),
		PluginIdleTimeout:   envInt("RELAYBOT_PLUGIN_IDLE_TIMEOUT", 300),
	}
	if err := ValidateLoopbackAddress("RELAYBOT_LISTEN", cfg.ListenAddr); err != nil {
		return Config{}, err
	}
	if cfg.DevBridgeAddr != "" {
		if err := ValidateLoopbackAddress("RELAYBOT_DEV_BRIDGE", cfg.DevBridgeAddr); err != nil {
			return Config{}, err
		}
	}
	if cfg.ExtListenAddr != "" {
		if err := ValidateLoopbackAddress("RELAYBOT_EXT_LISTEN", cfg.ExtListenAddr); err != nil {
			return Config{}, err
		}
	}
	if cfg.DefaultConcurrency < 1 {
		cfg.DefaultConcurrency = 1
	}
	if cfg.DefaultConcurrency > 16 {
		cfg.DefaultConcurrency = 16
	}
	if cfg.DefaultTimeout < 1 {
		cfg.DefaultTimeout = 15
	}
	if cfg.PluginIdleTimeout < 0 {
		cfg.PluginIdleTimeout = 0
	}
	if cfg.PluginIdleTimeout > 24*60*60 {
		cfg.PluginIdleTimeout = 24 * 60 * 60
	}
	if cfg.MaxEnabledPlugins < 1 || cfg.MaxEnabledPlugins > cfg.HardMaxPlugins {
		return Config{}, fmt.Errorf("invalid enabled plugin limit %d", cfg.MaxEnabledPlugins)
	}
	if cfg.HardMaxPlugins < 1 || cfg.HardMaxPlugins > 20 {
		return Config{}, fmt.Errorf("hard plugin limit must be between 1 and 20")
	}
	for _, directory := range []string{cfg.DataDir, cfg.PluginsDir, cfg.SecretsDir, cfg.LogDir} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return Config{}, fmt.Errorf("create %s: %w", directory, err)
		}
	}
	return cfg, nil
}

func ValidateLoopbackAddress(name, value string) error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(value))
	if err != nil {
		return fmt.Errorf("%s must be host:port: %w", name, err)
	}
	if host == "" {
		return fmt.Errorf("%s must bind explicitly to a loopback address", name)
	}
	if port == "" {
		return fmt.Errorf("%s is missing a port", name)
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("%s has an invalid port", name)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s must use a loopback address, got %q", name, host)
	}
	return nil
}

func envString(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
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

func envInt(key string, fallback int) int {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}
