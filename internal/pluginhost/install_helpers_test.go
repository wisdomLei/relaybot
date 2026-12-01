package pluginhost

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"relaybot/internal/config"
	"relaybot/internal/store"
)

func newInstallSupervisor(t *testing.T) (*Supervisor, *store.Store) {
	t.Helper()
	root := t.TempDir()
	st, err := store.Open(filepath.Join(root, "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{
		DataDir:            root,
		PluginsDir:         filepath.Join(root, "data", "plugins"),
		BuiltinPluginsDir:  filepath.Join(root, "builtins"),
		DefaultConcurrency: 4,
		DefaultTimeout:     15,
		HardMaxPlugins:     20,
	}
	return New(cfg, st, nil, sdkRuntime{}, logger), st
}

// peBytes builds a fake plugin executable with the native magic for the OS
// running the tests: PE on Windows, ELF on Linux, Mach-O on macOS. The upload
// validator checks the host's own format, so a fixed "MZ" prefix would make
// the suite fail on the other two platforms.
func peBytes(seed string) []byte {
	var header []byte
	switch runtime.GOOS {
	case "linux":
		header = []byte{0x7f, 'E', 'L', 'F', 2}
	case "darwin":
		header = []byte{0xcf, 0xfa, 0xed, 0xfe}
	default:
		header = []byte{'M', 'Z'}
	}
	return append(header, []byte(seed)...)
}

func hashOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func manifestMap(id, version, executable string) map[string]any {
	return map[string]any{
		"id": id, "name": "Demo " + id, "version": version,
		"executable": executable,
	}
}

func marshalJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal json: %v", err)
	}
	return raw
}

func writePluginDir(t *testing.T, dir, id, version string, exe []byte, extra map[string]any) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	manifest := manifestMap(id, version, "plugin.exe")
	for key, value := range extra {
		manifest[key] = value
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), marshalJSON(t, manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.exe"), exe, 0o600); err != nil {
		t.Fatalf("write executable: %v", err)
	}
}

func writeBuiltin(t *testing.T, s *Supervisor, id, version string, exe []byte, extra map[string]any) string {
	t.Helper()
	dir := filepath.Join(s.cfg.BuiltinPluginsDir, id)
	writePluginDir(t, dir, id, version, exe, extra)
	return dir
}

type zipFileSpec struct {
	name   string
	data   []byte
	mode   fs.FileMode
	method uint16
	flags  uint16
}

func buildZip(t *testing.T, specs []zipFileSpec) *zip.Reader {
	t.Helper()
	raw := zipBytes(t, specs)
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	return reader
}

func pluginZip(t *testing.T, prefix, id, version string, exe []byte, extra map[string]any) []byte {
	t.Helper()
	manifest := manifestMap(id, version, "plugin.exe")
	for key, value := range extra {
		manifest[key] = value
	}
	files := []zipFileSpec{
		{name: prefix + "plugin.json", data: marshalJSON(t, manifest), method: zip.Deflate},
		{name: prefix + "plugin.exe", data: exe, method: zip.Deflate},
	}
	return zipBytes(t, files)
}

func zipBytes(t *testing.T, specs []zipFileSpec) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, spec := range specs {
		header := &zip.FileHeader{Name: spec.name, Method: spec.method, Flags: spec.flags}
		if spec.mode != 0 {
			header.SetMode(spec.mode)
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", spec.name, err)
		}
		if _, err := entry.Write(spec.data); err != nil {
			t.Fatalf("write zip entry %q: %v", spec.name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buffer.Bytes()
}

func installZipBytes(t *testing.T, s *Supervisor, expectID string, archive []byte) (InstallResult, error) {
	t.Helper()
	return s.InstallZip(context.Background(), expectID, bytes.NewReader(archive), int64(len(archive)))
}
