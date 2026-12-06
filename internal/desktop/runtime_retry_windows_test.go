//go:build windows

package desktop

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// holdRuntimeOpen opens runtime.json without sharing so other opens fail with
// a sharing violation, the way a scanner or a rename can make a read fail on
// Windows. The returned release function closes the handle.
func holdRuntimeOpen(t *testing.T, path string) func() {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("runtime path: %v", err)
	}
	handle, err := syscall.CreateFile(name,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("open runtime.json exclusively: %v", err)
	}
	return func() { _ = syscall.CloseHandle(handle) }
}

func TestAttachRuntimeRetriesWindowsSharingViolation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	dir := t.TempDir()
	writeRuntimeFile(t, dir, strings.TrimPrefix(server.URL, "http://"), false)
	release := holdRuntimeOpen(t, filepath.Join(dir, "runtime.json"))
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		time.Sleep(40 * time.Millisecond)
		release()
	}()
	t.Cleanup(func() { <-closed })

	runtime, target, err := AttachRuntime(context.Background(), dir)
	if err != nil {
		t.Fatalf("AttachRuntime: %v", err)
	}
	if runtime.PID != 4242 || target != server.URL {
		t.Fatalf("runtime = %+v target = %q", runtime, target)
	}
}

func TestAttachRuntimeReportsPersistentWindowsSharingViolation(t *testing.T) {
	dir := t.TempDir()
	writeRuntimeFile(t, dir, "127.0.0.1:9", false)
	release := holdRuntimeOpen(t, filepath.Join(dir, "runtime.json"))
	defer release()

	start := time.Now()
	_, _, err := AttachRuntime(context.Background(), dir)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("AttachRuntime read a file that was held without sharing")
	}
	if errors.Is(err, ErrNoRuntime) || errors.Is(err, ErrStaleRuntime) {
		t.Fatalf("error = %v, want the sharing violation", err)
	}
	if elapsed < runtimeReadRetryDelay {
		t.Fatalf("returned after %v, before a single retry delay (retries skipped)", elapsed)
	}
}
