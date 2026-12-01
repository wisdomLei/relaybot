package coremgr

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	root := t.TempDir()
	manager, err := New(Options{
		Executable: filepath.Join(root, "golem-core.exe"),
		WorkDir:    filepath.Join(root, "core"),
		Addr:       "127.0.0.1:18080",
		DataDir:    filepath.Join(root, "data"),
		Logger:     testLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func TestEnsureConfigUsesLoopbackAndEnvLicense(t *testing.T) {
	t.Setenv("RELAYBOT_CORE_LICENSE", "TEST-LICENSE")
	manager := newTestManager(t)
	if err := manager.ensureConfig(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(manager.opts.WorkDir, "data", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	config := string(data)
	for _, want := range []string{
		"host = '127.0.0.1'",
		"port = 18080",
		"license = 'TEST-LICENSE'",
		"channels = ['sse']",
		"token = '" + manager.token + "'",
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("config missing %q:\n%s", want, config)
		}
	}
	if strings.Contains(config, "0.0.0.0") {
		t.Fatal("core must never listen on 0.0.0.0")
	}
}

func TestEnsureConfigFallsBackToLicenseFile(t *testing.T) {
	t.Setenv("RELAYBOT_CORE_LICENSE", "")
	manager := newTestManager(t)
	path := filepath.Join(manager.opts.DataDir, "core-license.txt")
	if err := os.WriteFile(path, []byte("FROM-FILE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.ensureConfig(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(manager.opts.WorkDir, "data", "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "license = 'FROM-FILE'") {
		t.Fatalf("expected license from file:\n%s", data)
	}
}

func TestEnsureConfigPreservesLicenseFromExistingConfig(t *testing.T) {
	t.Setenv("RELAYBOT_CORE_LICENSE", "")
	manager := newTestManager(t)
	path := filepath.Join(manager.opts.WorkDir, "data", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[core]\nlicense = 'OLD-LICENSE'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manager.ensureConfig(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "license = 'OLD-LICENSE'") {
		t.Fatalf("expected old license to survive regeneration:\n%s", data)
	}
}

func TestTokenIsPersistentAcrossManagers(t *testing.T) {
	root := t.TempDir()
	options := Options{
		Executable: filepath.Join(root, "golem-core.exe"),
		WorkDir:    filepath.Join(root, "core"),
		Addr:       "127.0.0.1:18080",
		DataDir:    filepath.Join(root, "data"),
		Logger:     testLogger(),
	}
	first, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	if first.token == "" || first.token != second.token {
		t.Fatal("token must be generated once and reused")
	}
	if len(first.token) < 32 {
		t.Fatalf("token too short: %d", len(first.token))
	}
}

func TestLoginQRCodeReusesLoginStream(t *testing.T) {
	var requests int32
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/login" {
			http.NotFound(writer, request)
			return
		}
		atomic.AddInt32(&requests, 1)
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(writer, "event: qrcode\ndata: https://api.qrtool.cn/?text=http://weixin.qq.com/x/cached1\n\n")
		writer.(http.Flusher).Flush()
		<-release
	}))
	root := t.TempDir()
	manager, err := New(Options{
		Executable: filepath.Join(root, "golem-core.exe"),
		WorkDir:    filepath.Join(root, "core"),
		Addr:       server.URL,
		DataDir:    filepath.Join(root, "data"),
		Logger:     testLogger(),
	})
	if err != nil {
		close(release)
		server.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	first, err := manager.LoginQRCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	second, err := manager.LoginQRCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(&requests); got != 1 {
		t.Fatalf("login stream opened %d times, want 1", got)
	}
	if first.Text != "http://weixin.qq.com/x/cached1" || second.Text != first.Text {
		t.Fatalf("unexpected QR codes: %q %q", first.Text, second.Text)
	}
	_ = manager.Stop(context.Background())
	close(release)
	server.Close()
}
