// Package desktop implements the Windows desktop shell for RelayBot.
//
// The shell owns the user-facing lifecycle: it reads relaybot.json next to the
// executable, runs a one-time loopback bootstrap wizard on first launch,
// supervises the host and plugin-runner child processes, and exposes a tray
// icon. The host and runner are the same executable invoked with --mode=host
// and --mode=runner; the desktop shell itself is the default user entry.
//
// Platform-specific pieces (mutex, tray, browser, console handler) live in
// *_windows.go files with portable stubs so the package still builds on other
// platforms.
package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// ConfigFileName is the desktop configuration file next to the executable.
	ConfigFileName = "relaybot.json"
	// DefaultDataDir is the config value when data_dir is absent.
	DefaultDataDir = "data"
	// DefaultLogDir is the config value when log_dir is absent.
	DefaultLogDir = "logs"
	// DefaultListen is the default loopback panel address.
	DefaultListen = "127.0.0.1:8090"
	// ListenAuto asks the host to pick the first free loopback port.
	ListenAuto = "auto"
)

// Config mirrors relaybot.json. Unknown fields written by the host are
// preserved when the desktop shell rewrites the file.
type Config struct {
	DataDir string `json:"data_dir"`
	Listen  string `json:"listen"`
	LogDir  string `json:"log_dir"`
}

// DefaultConfig returns the config used when relaybot.json does not exist.
func DefaultConfig() Config {
	return Config{DataDir: DefaultDataDir, Listen: DefaultListen, LogDir: DefaultLogDir}
}

// Normalize fills empty fields with their default values and trims whitespace.
func (c Config) Normalize() Config {
	if strings.TrimSpace(c.DataDir) == "" {
		c.DataDir = DefaultDataDir
	}
	if strings.TrimSpace(c.LogDir) == "" {
		c.LogDir = DefaultLogDir
	}
	if strings.TrimSpace(c.Listen) == "" {
		c.Listen = DefaultListen
	}
	c.DataDir = strings.TrimSpace(c.DataDir)
	c.Listen = strings.TrimSpace(c.Listen)
	c.LogDir = strings.TrimSpace(c.LogDir)
	return c
}

// Layout is the resolved, absolute set of paths used by the shell.
type Layout struct {
	Root           string
	DataDir        string
	LogDir         string
	Listen         string
	ConfigPath     string
	RuntimePath    string
	SetupTokenPath string
	HostLogPath    string
	RunnerLogPath  string
}

// LayoutFor resolves relative config paths against root.
func LayoutFor(root string, cfg Config) Layout {
	cfg = cfg.Normalize()
	dataDir := ResolvePath(root, cfg.DataDir)
	logDir := ResolvePath(root, cfg.LogDir)
	return Layout{
		Root:           root,
		DataDir:        dataDir,
		LogDir:         logDir,
		Listen:         cfg.Listen,
		ConfigPath:     filepath.Join(root, ConfigFileName),
		RuntimePath:    filepath.Join(dataDir, "runtime.json"),
		SetupTokenPath: filepath.Join(dataDir, "setup-token.txt"),
		HostLogPath:    filepath.Join(logDir, "desktop-host.log"),
		RunnerLogPath:  filepath.Join(logDir, "desktop-runner.log"),
	}
}

// ResolvePath resolves value against root unless it is already absolute.
func ResolvePath(root, value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return filepath.Clean(root)
	}
	if filepath.IsAbs(value) {
		return filepath.Clean(value)
	}
	return filepath.Clean(filepath.Join(root, value))
}

// StorePath converts an absolute path beneath root back to a relative config
// value. Paths outside root are stored absolute.
func StorePath(root, absolute string) string {
	absolute = filepath.Clean(absolute)
	rel, err := filepath.Rel(root, absolute)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return absolute
	}
	return rel
}

// LoadConfig reads relaybot.json. The boolean reports whether the file
// existed. A missing file is not an error and yields defaults.
func LoadConfig(root string) (Config, bool, error) {
	path := filepath.Join(root, ConfigFileName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return DefaultConfig(), false, nil
	}
	if err != nil {
		return Config{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	cfg := DefaultConfig()
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return Config{}, true, fmt.Errorf("parse %s: %w", path, err)
	}
	for key, target := range map[string]*string{
		"data_dir": &cfg.DataDir,
		"listen":   &cfg.Listen,
		"log_dir":  &cfg.LogDir,
	} {
		value, ok := fields[key]
		if !ok {
			continue
		}
		if err := json.Unmarshal(value, target); err != nil {
			return Config{}, true, fmt.Errorf("%s: field %q must be a string: %w", path, key, err)
		}
	}
	cfg = cfg.Normalize()
	if err := ValidateListen(cfg.Listen); err != nil {
		return Config{}, true, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, true, nil
}

// SaveConfig writes relaybot.json atomically and preserves unknown fields.
func SaveConfig(root string, cfg Config) error {
	cfg = cfg.Normalize()
	if err := ValidateListen(cfg.Listen); err != nil {
		return err
	}
	path := filepath.Join(root, ConfigFileName)
	fields := map[string]json.RawMessage{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &fields)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read existing %s: %w", path, err)
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	for key, value := range map[string]string{
		"data_dir": cfg.DataDir,
		"listen":   cfg.Listen,
		"log_dir":  cfg.LogDir,
	} {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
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

// IsAutoListen reports whether listen asks the host to pick a port.
func IsAutoListen(listen string) bool {
	return strings.EqualFold(strings.TrimSpace(listen), ListenAuto)
}

// ValidateListen accepts "auto" or an explicit loopback host:port.
func ValidateListen(listen string) error {
	listen = strings.TrimSpace(listen)
	if listen == "" {
		return errors.New("listen must not be empty")
	}
	if IsAutoListen(listen) {
		return nil
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("listen %q must be host:port or %q: %w", listen, ListenAuto, err)
	}
	if strings.TrimSpace(host) == "" {
		return fmt.Errorf("listen %q must name a loopback address, not every interface", listen)
	}
	if !isLoopbackHost(host) {
		return fmt.Errorf("listen %q must use a loopback address", listen)
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return fmt.Errorf("listen %q has an invalid port", listen)
	}
	return nil
}

// ListenPort extracts the numeric port from an explicit listen address.
func ListenPort(listen string) (int, error) {
	if IsAutoListen(listen) {
		return 0, errors.New("listen is auto; the port is chosen by the host")
	}
	if err := ValidateListen(listen); err != nil {
		return 0, err
	}
	_, port, _ := net.SplitHostPort(strings.TrimSpace(listen))
	number, _ := strconv.Atoi(port)
	return number, nil
}

// ListenFromPort builds a loopback listen value from a port number.
func ListenFromPort(port int) (string, error) {
	if port < 1 || port > 65535 {
		return "", fmt.Errorf("port %d is outside 1-65535", port)
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}

// CheckListenAvailable reports whether an explicit listen address can be
// bound. It is a best-effort pre-flight check; the host still owns the real
// bind.
func CheckListenAvailable(listen string) error {
	if IsAutoListen(listen) {
		return nil
	}
	if err := ValidateListen(listen); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", strings.TrimSpace(listen))
	if err != nil {
		return fmt.Errorf("listen address %s is not available (port busy or blocked): %w", listen, err)
	}
	return listener.Close()
}

func isLoopbackHost(host string) bool {
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
