package wechat

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"relaybot/internal/config"
)

// DefaultCoreAddr is the loopback address Golem Core listens on.
const DefaultCoreAddr = "127.0.0.1:18080"

// CoreConfig is the WeChat adapter's local Core management configuration. It
// lives with the adapter so the generic host config stays channel-neutral.
type CoreConfig struct {
	WorkDir    string
	Executable string
	Addr       string
}

// LoadCoreConfig reads the adapter-owned environment variables and prepares
// its work directory. A missing executable is not an error: the host simply
// does not install the WeChat adapter, and extension adapters can still run.
func LoadCoreConfig(root, dataDir string) (CoreConfig, error) {
	cfg := CoreConfig{
		WorkDir:    filepath.Join(dataDir, "core"),
		Executable: envPath("RELAYBOT_CORE_EXE", filepath.Join(root, "core", "golem-core.exe")),
		Addr:       envString("RELAYBOT_CORE_ADDR", DefaultCoreAddr),
	}
	if err := config.ValidateLoopbackAddress("RELAYBOT_CORE_ADDR", cfg.Addr); err != nil {
		return CoreConfig{}, err
	}
	if err := os.MkdirAll(cfg.WorkDir, 0o700); err != nil {
		return CoreConfig{}, fmt.Errorf("create core work dir: %w", err)
	}
	return cfg, nil
}

// Available reports whether this host has a local Core executable to manage.
func (c CoreConfig) Available() bool {
	if strings.TrimSpace(c.Executable) == "" {
		return false
	}
	info, err := os.Stat(c.Executable)
	return err == nil && info.Mode().IsRegular()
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
	if absolute, err := filepath.Abs(value); err == nil {
		return absolute
	}
	return value
}
