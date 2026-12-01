package extserver

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"relaybot/internal/security"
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
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("extserver: write bootstrap token: %w", err)
	}
	if err := security.ProtectFile(path); err != nil {
		return "", fmt.Errorf("extserver: protect bootstrap token: %w", err)
	}
	return token, nil
}
