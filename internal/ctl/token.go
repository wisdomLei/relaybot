// Package ctl implements the local control surface: the loopback-only
// /ctl/v1 API mounted on the panel listener and the `relaybot ctl` client that
// talks to it. It is deliberately separate from the admin panel session: the
// CLI authenticates with its own token file, never a browser cookie.
package ctl

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/wisdomLei/relaybot/internal/security"
)

// EnsureToken reads the local control token from path, creating it with
// restricted permissions on first start. The token is the only way the CLI may
// reach /ctl/v1, so it lives beside the extension bootstrap token and is never
// written to configuration or logs.
func EnsureToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("ctl: control token path is empty")
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if token := strings.TrimSpace(string(raw)); token != "" {
			return token, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("ctl: read control token: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("ctl: create secret directory: %w", err)
	}
	token, err := security.RandomToken(32)
	if err != nil {
		return "", fmt.Errorf("ctl: generate control token: %w", err)
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("ctl: write control token: %w", err)
	}
	if err := security.ProtectFile(path); err != nil {
		return "", fmt.Errorf("ctl: protect control token: %w", err)
	}
	return token, nil
}
