package desktop

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRuntimeFile(t *testing.T, dataDir, listen string, setupRequired bool) {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(
		`{"pid":4242,"listen":%q,"started_at":"2026-12-05T10:00:00Z","setup_required":%t}`,
		listen, setupRequired,
	)
	if err := os.WriteFile(filepath.Join(dataDir, "runtime.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadRuntime(t *testing.T) {
	dir := t.TempDir()
	writeRuntimeFile(t, dir, "127.0.0.1:8123", true)
	runtime, err := ReadRuntime(dir)
	if err != nil {
		t.Fatalf("ReadRuntime: %v", err)
	}
	if runtime.PID != 4242 || runtime.Listen != "127.0.0.1:8123" ||
		!runtime.SetupRequired || runtime.StartedAt != "2026-12-05T10:00:00Z" {
		t.Fatalf("unexpected runtime: %+v", runtime)
	}
	if _, err := ReadRuntime(t.TempDir()); !errors.Is(err, ErrNoRuntime) {
		t.Fatalf("missing runtime error = %v, want ErrNoRuntime", err)
	}
}

func TestAttachRuntimeHealthy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	dir := t.TempDir()
	writeRuntimeFile(t, dir, listen, false)

	runtime, target, err := AttachRuntime(context.Background(), dir)
	if err != nil {
		t.Fatalf("AttachRuntime: %v", err)
	}
	if runtime.PID != 4242 {
		t.Fatalf("runtime = %+v", runtime)
	}
	if target != server.URL {
		t.Fatalf("target = %q, want %q", target, server.URL)
	}
}

func TestAttachRuntimeStale(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	dir := t.TempDir()
	writeRuntimeFile(t, dir, listen, false)

	_, _, err := AttachRuntime(context.Background(), dir)
	if !errors.Is(err, ErrStaleRuntime) {
		t.Fatalf("error = %v, want ErrStaleRuntime", err)
	}
}

// swapReadRuntime replaces the read seam for one test.
func swapReadRuntime(t *testing.T, reader func(string) (Runtime, error)) {
	t.Helper()
	original := readRuntime
	readRuntime = reader
	t.Cleanup(func() { readRuntime = original })
}

func TestAttachRuntimeRetriesTransientReadErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")

	calls := 0
	swapReadRuntime(t, func(string) (Runtime, error) {
		calls++
		if calls < runtimeReadAttempts {
			return Runtime{}, errors.New("read runtime.json: sharing violation")
		}
		return Runtime{PID: 4242, Listen: listen}, nil
	})

	runtime, target, err := AttachRuntime(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("AttachRuntime: %v", err)
	}
	if calls != runtimeReadAttempts {
		t.Fatalf("read attempts = %d, want %d", calls, runtimeReadAttempts)
	}
	if runtime.PID != 4242 || target != server.URL {
		t.Fatalf("runtime = %+v target = %q", runtime, target)
	}
}

func TestAttachRuntimeDoesNotRetryMissingRuntime(t *testing.T) {
	calls := 0
	swapReadRuntime(t, func(string) (Runtime, error) {
		calls++
		return Runtime{}, fmt.Errorf("%w: runtime.json", ErrNoRuntime)
	})

	_, _, err := AttachRuntime(context.Background(), t.TempDir())
	if !errors.Is(err, ErrNoRuntime) {
		t.Fatalf("error = %v, want ErrNoRuntime", err)
	}
	if calls != 1 {
		t.Fatalf("read attempts = %d, want 1 (missing runtime must not be retried)", calls)
	}
}

func TestAttachRuntimeReportsPersistentReadFailure(t *testing.T) {
	calls := 0
	swapReadRuntime(t, func(string) (Runtime, error) {
		calls++
		return Runtime{}, errors.New("read runtime.json: sharing violation")
	})

	_, _, err := AttachRuntime(context.Background(), t.TempDir())
	if err == nil {
		t.Fatal("AttachRuntime accepted a permanently unreadable runtime.json")
	}
	if errors.Is(err, ErrNoRuntime) || errors.Is(err, ErrStaleRuntime) {
		t.Fatalf("error = %v, want the underlying read error", err)
	}
	if calls != runtimeReadAttempts {
		t.Fatalf("read attempts = %d, want %d", calls, runtimeReadAttempts)
	}
}

func TestCheckHealthRejectsUnexpectedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("starting"))
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")
	if err := CheckHealth(context.Background(), listen); err == nil {
		t.Fatal("CheckHealth accepted a non-ok body")
	}
}

func TestRequestShutdownSendsTokenHeader(t *testing.T) {
	var gotToken string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/internal/shutdown" {
			http.NotFound(w, r)
			return
		}
		gotToken = r.Header.Get("X-RelayBot-Shutdown-Token")
		if gotToken != "secret-token" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	listen := strings.TrimPrefix(server.URL, "http://")

	if err := requestShutdown(context.Background(), listen, "secret-token"); err != nil {
		t.Fatalf("requestShutdown: %v", err)
	}
	if gotToken != "secret-token" {
		t.Fatalf("header token = %q", gotToken)
	}
	if err := requestShutdown(context.Background(), listen, "wrong"); err == nil {
		t.Fatal("requestShutdown accepted a 403 response")
	}
}
