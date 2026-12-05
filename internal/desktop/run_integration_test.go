package desktop

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve loopback port: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func waitForOpenURL(t *testing.T, opened <-chan string, predicate func(string) bool) string {
	t.Helper()
	deadline := time.After(8 * time.Second)
	for {
		select {
		case target := <-opened:
			if predicate(target) {
				return target
			}
		case <-deadline:
			t.Fatal("expected URL was not opened")
		}
	}
}

// TestRunFirstStartBootstrapAttachAndShutdown exercises the full Run glue:
// bootstrap wizard, child supervision, setup URL, second-instance attach, and
// graceful shutdown on context cancellation.
func TestRunFirstStartBootstrapAttachAndShutdown(t *testing.T) {
	root := t.TempDir()
	t.Setenv("RELAYBOT_FAKE_HOST", "1")
	t.Setenv("RELAYBOT_FAKE_RUNNER", "1")

	opened := make(chan string, 8)
	logs := &syncBuffer{}
	openURL := func(target string) error {
		opened <- target
		// Force the error path too: the returned error contains the full
		// tokenised URL, which must be redacted before it reaches the log.
		return fmt.Errorf("cannot open %s", target)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- Run(Spec{
			Root: root, Executable: os.Args[0],
			HostArgs:   []string{"-test.run=TestFakeHostProcess"},
			RunnerArgs: []string{"-test.run=TestFakeRunnerProcess"},
			NoTray:     true, Silent: true,
			Context:         ctx,
			StartTimeout:    10 * time.Second,
			ShutdownTimeout: 5 * time.Second,
			Logger:          slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
			OpenURL:         openURL,
			OpenDirectory:   func(string) error { return nil },
		})
	}()

	bootstrapURL := waitForOpenURL(t, opened, func(target string) bool {
		return strings.Contains(target, "?token=")
	})
	parsed, err := url.Parse(bootstrapURL)
	if err != nil {
		t.Fatalf("parse bootstrap URL: %v", err)
	}
	port := freeLoopbackPort(t)
	form := url.Values{
		"token":    {parsed.Query().Get("token")},
		"mode":     {"fixed"},
		"port":     {strconv.Itoa(port)},
		"data_dir": {filepath.Join(root, "data")},
	}
	client := noRedirectClient()
	posted := make(chan error, 1)
	go func() {
		response, err := client.PostForm(parsed.Scheme+"://"+parsed.Host+"/", form)
		if err != nil {
			posted <- err
			return
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		if response.StatusCode != http.StatusSeeOther {
			posted <- fmt.Errorf("bootstrap POST status %d", response.StatusCode)
			return
		}
		posted <- nil
	}()

	layout := LayoutFor(root, Config{DataDir: "data", LogDir: "logs", Listen: "127.0.0.1:" + strconv.Itoa(port)})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, _, err := AttachRuntime(context.Background(), layout.DataDir); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("host did not become healthy")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case err := <-posted:
		if err != nil {
			t.Fatalf("bootstrap POST: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("bootstrap POST did not complete")
	}
	loaded, exists, err := LoadConfig(root)
	if err != nil || !exists {
		t.Fatalf("LoadConfig = %+v, %v, %v", loaded, exists, err)
	}
	if loaded.Listen != "127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("persisted listen = %q", loaded.Listen)
	}

	// A healthy instance must be attached instead of spawning duplicates.
	secondDone := make(chan error, 1)
	go func() {
		secondDone <- Run(Spec{
			Root: root, Executable: os.Args[0],
			NoTray: true, NoBrowser: true, Silent: true,
			StartTimeout: 5 * time.Second, Logger: discardLogger(),
		})
	}()
	select {
	case err := <-secondDone:
		if err != nil {
			t.Fatalf("second Run attach: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("second Run did not attach")
	}

	// The tokenised setup URL should have been opened after startup.
	waitForOpenURL(t, opened, func(target string) bool {
		return strings.Contains(target, "/setup?token=fake-setup-token")
	})

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run returned %v after cancellation", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not shut down")
	}
	if _, err := os.Stat(layout.RuntimePath); !os.IsNotExist(err) {
		t.Fatalf("runtime.json still present after shutdown: %v", err)
	}

	// Bootstrap and setup tokens are user-only secrets; logs must contain the
	// redacted base URL, never the tokenised URL or the token itself.
	logText := logs.String()
	bootstrapSecret := parsed.Query().Get("token")
	if strings.Contains(logText, "token=") ||
		strings.Contains(logText, bootstrapSecret) ||
		strings.Contains(logText, "fake-setup-token") {
		t.Fatalf("logs leaked a token:\n%s", logText)
	}
	if !strings.Contains(logText, "waiting for bootstrap page") {
		t.Fatalf("expected bootstrap log line is missing:\n%s", logText)
	}
}
