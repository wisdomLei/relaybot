package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestFileDocumentKeepsUnknownKeys exercises the raw-map API directly: the
// desktop shell rewrites relaybot.json through it, so unknown keys must survive.
func TestFileDocumentKeepsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)
	original := `{"listen":"auto","data_dir":"old","theme":"dark","future":{"a":1}}`
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}

	document, exists, err := ReadFileDocument(path, false)
	if err != nil || !exists {
		t.Fatalf("ReadFileDocument = %+v, %v, %v", document, exists, err)
	}
	if document.Values.Listen == nil || *document.Values.Listen != "auto" {
		t.Fatalf("listen = %v", document.Values.Listen)
	}
	if document.Raw["theme"] == nil || document.Raw["future"] == nil {
		t.Fatalf("raw object missing user keys: %v", document.Raw)
	}

	listen := "127.0.0.1:8090"
	dataDir := "new"
	logDir := "logs"
	if err := WriteFileDocument(document, FileConfig{Listen: &listen, DataDir: &dataDir, LogDir: &logDir}); err != nil {
		t.Fatalf("WriteFileDocument: %v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("rewritten file is not JSON: %v\n%s", err, raw)
	}
	if fields["theme"] != "dark" || fields["future"] == nil {
		t.Fatalf("unknown keys lost: %v", fields)
	}
	if fields["listen"] != listen || fields["data_dir"] != dataDir || fields["log_dir"] != logDir {
		t.Fatalf("known keys not written: %v", fields)
	}
}

// TestReadFileDocumentTolerances pins the file-level behavior the desktop and
// host shared before the unification: a missing file is fine unless required,
// an empty JSON object is fine, and invalid JSON is reported as malformed.
func TestReadFileDocumentTolerances(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ConfigFileName)

	if document, exists, err := ReadFileDocument(path, false); err != nil || exists || document.Raw != nil {
		t.Fatalf("missing file = %+v, %v, %v", document, exists, err)
	}
	if _, _, err := ReadFileDocument(path, true); err == nil {
		t.Fatal("a required missing file must fail")
	}

	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if document, exists, err := ReadFileDocument(path, false); err != nil || !exists || document.Values.Listen != nil {
		t.Fatalf("empty object = %+v, %v, %v", document, exists, err)
	}

	if err := os.WriteFile(path, []byte(`{"listen":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFileDocument(path, false); !errors.Is(err, ErrMalformedFile) {
		t.Fatalf("invalid JSON error = %v, want ErrMalformedFile", err)
	}

	if err := os.WriteFile(path, []byte(`{"data_dir": 7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFileDocument(path, false); err == nil {
		t.Fatal("a non-string data_dir must fail like before")
	}
}
