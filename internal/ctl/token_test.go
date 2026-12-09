package ctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureTokenCreatesStableFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets", "ctl.token")
	first, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("EnsureToken: %v", err)
	}
	if strings.TrimSpace(first) == "" {
		t.Fatal("generated token is empty")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if strings.TrimSpace(string(raw)) != first {
		t.Fatalf("token file = %q, want %q", raw, first)
	}

	second, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("EnsureToken second call: %v", err)
	}
	if second != first {
		t.Fatalf("second read = %q, want the existing %q", second, first)
	}
}

func TestEnsureTokenReusesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ctl.token")
	if err := os.WriteFile(path, []byte("  existing-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("EnsureToken: %v", err)
	}
	if token != "existing-token" {
		t.Fatalf("token = %q, want existing-token", token)
	}
}

func TestEnsureTokenRejectsEmptyPath(t *testing.T) {
	if _, err := EnsureToken("   "); err == nil {
		t.Fatal("EnsureToken accepted an empty path")
	}
}
