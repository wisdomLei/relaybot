package extserver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wisdomLei/relaybot/internal/security"
)

// EnsureBootstrapToken reads the registration token from path, creating it with
// restricted permissions on first start. The token is the only way an extension
// may register, so it is stored like a secret rather than in configuration.
func EnsureBootstrapToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("extserver: bootstrap token path is empty")
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if token := strings.TrimSpace(string(raw)); token != "" {
			return token, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("extserver: read bootstrap token: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("extserver: create secret directory: %w", err)
	}
	token, err := security.RandomToken(32)
	if err != nil {
		return "", fmt.Errorf("extserver: generate bootstrap token: %w", err)
	}
	if err := WriteBootstrapToken(path, token); err != nil {
		return "", err
	}
	return token, nil
}

// WriteBootstrapToken stores a caller-supplied registration token at path. It is
// used when the deployment provides RELAYBOT_EXT_TOKEN as an environment
// variable: adapters receive only the file path, so the value must exist on disk.
// The value is never logged.
func WriteBootstrapToken(path, token string) error {
	path = strings.TrimSpace(path)
	token = strings.TrimSpace(token)
	if path == "" {
		return errors.New("extserver: bootstrap token path is empty")
	}
	if token == "" {
		return errors.New("extserver: bootstrap token is empty")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("extserver: create secret directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return fmt.Errorf("extserver: write bootstrap token: %w", err)
	}
	if err := security.ProtectFile(path); err != nil {
		return fmt.Errorf("extserver: protect bootstrap token: %w", err)
	}
	return nil
}
