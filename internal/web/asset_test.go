package web

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"relaybot/internal/store"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	source := image.NewRGBA(image.Rect(0, 0, 8, 6))
	source.Set(2, 2, color.RGBA{R: 200, G: 80, B: 40, A: 255})
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, source); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buffer.Bytes()
}

func writePluginAsset(t *testing.T, server *Server, relative string, data []byte) {
	t.Helper()
	full := filepath.Join(server.cfg.PluginsDir, "archive", "data", filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, data, 0o600); err != nil {
		t.Fatalf("write asset: %v", err)
	}
}

func assetRequest(path string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, "/plugins/archive/console/asset?path="+path, nil)
	request.SetPathValue("id", "archive")
	return request
}

func TestNormalizeAssetPath(t *testing.T) {
	valid := []string{"blobs/e1.bin", "thumbs/e1.jpg", "a/b/c.png"}
	for _, raw := range valid {
		if got, ok := normalizeAssetPath(raw); !ok || got != raw {
			t.Fatalf("normalizeAssetPath(%q) = %q, %v", raw, got, ok)
		}
	}
	invalid := []string{
		"", " ", "/etc/passwd", "../secret", "blobs/../../secret", "blobs//e1.bin",
		"./e1.bin", "blobs/.hidden", `blobs\e1.bin`, "C:/secret", "blobs/e1.bin:stream",
		"blobs/\x00e1.bin",
	}
	for _, raw := range invalid {
		if _, ok := normalizeAssetPath(raw); ok {
			t.Fatalf("normalizeAssetPath(%q) accepted a bad path", raw)
		}
	}
	long := make([]byte, 600)
	for index := range long {
		long[index] = 'a'
	}
	if _, ok := normalizeAssetPath(string(long)); ok {
		t.Fatal("overlong path accepted")
	}
}

func TestConsoleAssetServesImage(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	imageBytes := testPNG(t)
	writePluginAsset(t, server, "blobs/e1.bin", imageBytes)

	recorder := httptest.NewRecorder()
	server.handlePluginConsoleAsset(recorder, assetRequest("blobs%2Fe1.bin"), store.AdminSession{Actor: "admin"})

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "private, max-age=300" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if !bytes.Equal(recorder.Body.Bytes(), imageBytes) {
		t.Fatal("served bytes differ from the stored image")
	}
}

func TestConsoleAssetRejections(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	writePluginAsset(t, server, "html/e1.bin", []byte("<html><script>alert(1)</script></html>"))
	writePluginAsset(t, server, "empty/e1.bin", nil)

	cases := []struct {
		name   string
		path   string
		status int
	}{
		{name: "missing", path: "blobs/missing.bin", status: http.StatusNotFound},
		{name: "traversal", path: "..%2F..%2Fconfig.toml", status: http.StatusNotFound},
		{name: "dot segment", path: "blobs%2F..%2Fsecret", status: http.StatusNotFound},
		{name: "not an image", path: "html%2Fe1.bin", status: http.StatusUnsupportedMediaType},
		{name: "empty file", path: "empty%2Fe1.bin", status: http.StatusNotFound},
		{name: "directory", path: "blobs", status: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			server.handlePluginConsoleAsset(recorder, assetRequest(tc.path), store.AdminSession{Actor: "admin"})
			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.status)
			}
		})
	}
}

func TestConsoleAssetUnknownPlugin(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	request := httptest.NewRequest(http.MethodGet, "/plugins/ghost/console/asset?path=blobs%2Fe1.bin", nil)
	request.SetPathValue("id", "ghost")
	recorder := httptest.NewRecorder()
	server.handlePluginConsoleAsset(recorder, request, store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestConsoleAssetRejectsSymlink(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	imageBytes := testPNG(t)
	writePluginAsset(t, server, "blobs/e1.bin", imageBytes)
	link := filepath.Join(server.cfg.PluginsDir, "archive", "data", "blobs", "link.bin")
	if err := os.Symlink(filepath.Join("e1.bin"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	recorder := httptest.NewRecorder()
	server.handlePluginConsoleAsset(recorder, assetRequest("blobs%2Flink.bin"), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
}
