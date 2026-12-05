package extserver

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteBootstrapTokenRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secrets", "extension.token")
	if err := WriteBootstrapToken(path, "env-token-value"); err != nil {
		t.Fatalf("WriteBootstrapToken: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "env-token-value\n" {
		t.Fatalf("token file = %q", raw)
	}
	token, err := EnsureBootstrapToken(path)
	if err != nil {
		t.Fatalf("EnsureBootstrapToken: %v", err)
	}
	if token != "env-token-value" {
		t.Fatalf("token = %q", token)
	}
}

func TestWriteBootstrapTokenRejectsEmptyValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extension.token")
	if err := WriteBootstrapToken("", "value"); err == nil {
		t.Fatal("empty path was accepted")
	}
	if err := WriteBootstrapToken(path, "  "); err == nil {
		t.Fatal("empty token was accepted")
	}
}
