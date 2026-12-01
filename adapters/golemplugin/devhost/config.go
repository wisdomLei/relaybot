package devhost

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/golemwx/sdk"

	"relaybot/internal/security"
)

// FileConfig is the development host's local plugin config store.
type FileConfig struct {
	Path string
}

// Read returns the local config file, or an empty config when it is missing.
func (c *FileConfig) Read(context.Context) ([]byte, error) {
	if c == nil || c.Path == "" {
		return []byte{}, nil
	}
	value, err := os.ReadFile(c.Path)
	if errors.Is(err, os.ErrNotExist) {
		return []byte{}, nil
	}
	if err != nil {
		return nil, err
	}
	return value, nil
}

// Save atomically replaces the local config file.
func (c *FileConfig) Save(_ context.Context, value []byte) error {
	if c == nil || c.Path == "" {
		return sdk.NewError(sdk.CategoryFailedPrecondition, "plugin.config", "config path is not configured")
	}
	if len(value) == 0 {
		return sdk.NewError(sdk.CategoryInvalidArgument, "plugin.config", "config is empty")
	}
	if err := os.MkdirAll(filepath.Dir(c.Path), 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(c.Path), ".config-*")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(value); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, c.Path); err != nil {
		return err
	}
	_ = security.ProtectFile(c.Path)
	return nil
}
