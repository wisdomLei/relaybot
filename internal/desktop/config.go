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
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"

	"github.com/wisdomLei/relaybot/internal/config"
)

const (
	// ConfigFileName is the desktop configuration file next to the executable.
	ConfigFileName = config.ConfigFileName
	// DefaultDataDir is the config value when data_dir is absent.
	DefaultDataDir = config.DefaultDataDir
	// DefaultLogDir is the config value when log_dir is absent.
	DefaultLogDir = config.DefaultLogDir
	// DefaultListen is the default loopback panel address.
	DefaultListen = config.DefaultListenAddr
	// ListenAuto asks the host to pick the first free loopback port.
	ListenAuto = config.AutoListenAddr
)

// Config is the desktop shell's view of relaybot.json. The key names and the
// file encoding live in internal/config; this type stays the shell's exported
// shape so existing callers and tests keep working.
type Config struct {
	DataDir string
	Listen  string
	LogDir  string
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

// LoadConfig reads relaybot.json next to root. The boolean reports whether the
// file existed. A missing file is not an error and yields defaults.
func LoadConfig(root string) (Config, bool, error) {
	return LoadConfigFile(filepath.Join(root, ConfigFileName))
}

// LoadConfigFile reads relaybot.json at path, which need not be next to the
// install root. Parsing, defaults, and the listen check are shared with the
// host through internal/config.
func LoadConfigFile(path string) (Config, bool, error) {
	document, exists, err := config.ReadFileDocument(path, false)
	if err != nil {
		return Config{}, exists, err
	}
	cfg := Config{}
	if document.Values.DataDir != nil {
		cfg.DataDir = *document.Values.DataDir
	}
	if document.Values.Listen != nil {
		cfg.Listen = *document.Values.Listen
	}
	if document.Values.LogDir != nil {
		cfg.LogDir = *document.Values.LogDir
	}
	cfg = cfg.Normalize()
	if err := ValidateListen(cfg.Listen); err != nil {
		return Config{}, exists, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, exists, nil
}

// SaveConfig writes relaybot.json next to root atomically and preserves
// unknown fields.
func SaveConfig(root string, cfg Config) error {
	return SaveConfigFile(filepath.Join(root, ConfigFileName), cfg)
}

// SaveConfigFile writes relaybot.json at path atomically. The existing file is
// loaded as a raw document first, so keys this build does not know about are
// written back unchanged. A file that exists but is not valid JSON is replaced
// rather than blocking the save (the historical desktop behavior).
func SaveConfigFile(path string, cfg Config) error {
	cfg = cfg.Normalize()
	if err := ValidateListen(cfg.Listen); err != nil {
		return err
	}
	raw, _, err := config.ReadRawDocument(path, false)
	if err != nil {
		if !errors.Is(err, config.ErrMalformedFile) {
			return err
		}
		// Keep the historical behavior: an unparsable relaybot.json is
		// replaced instead of blocking the save.
		raw = nil
	}
	return config.WriteFileDocument(config.FileDocument{Path: path, Raw: raw}, config.FileConfig{
		DataDir: &cfg.DataDir,
		Listen:  &cfg.Listen,
		LogDir:  &cfg.LogDir,
	})
}

// IsAutoListen reports whether listen asks the host to pick a port.
func IsAutoListen(listen string) bool {
	return config.IsAutoListen(listen)
}

// ValidateListen accepts "auto" or an explicit loopback host:port. It is the
// same check the host applies to relaybot.json's listen field.
func ValidateListen(listen string) error {
	return config.ValidateListenAddress(listen)
}

// ListenPort extracts the numeric port from an explicit listen address.
func ListenPort(listen string) (int, error) {
	return config.ListenPort(listen)
}

// ListenFromPort builds a loopback listen value from a port number.
func ListenFromPort(port int) (string, error) {
	return config.ListenFromPort(port)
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
