package devbridge

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"relaybot/internal/security"
)

// EnsureToken returns the persisted dev-bridge token, creating it on first use.
// Failure to create or protect the token is fatal for a bridge-enabled host.
func EnsureToken(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("dev bridge token path is empty")
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		if token := strings.TrimSpace(string(raw)); token != "" {
			return token, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read dev bridge token: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", fmt.Errorf("create dev bridge secret directory: %w", err)
	}
	token, err := security.RandomToken(32)
	if err != nil {
		return "", fmt.Errorf("generate dev bridge token: %w", err)
	}
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write dev bridge token: %w", err)
	}
	if err := security.ProtectFile(path); err != nil {
		return "", fmt.Errorf("protect dev bridge token: %w", err)
	}
	return token, nil
}

func bearerToken(request *http.Request) string {
	header := strings.TrimSpace(request.Header.Get("Authorization"))
	if header == "" {
		return ""
	}
	scheme, value, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}
