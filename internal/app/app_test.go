package app

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"relaybot/internal/config"
)

func TestRunHostRuntimeInfoAndShutdown(t *testing.T) {
	for _, key := range []string{
		"RELAYBOT_CONFIG",
		"RELAYBOT_DATA_DIR",
		"RELAYBOT_LISTEN",
		"RELAYBOT_LOG_DIR",
		"RELAYBOT_EXT_LISTEN",
		"RELAYBOT_EXT_TOKEN",
		"RELAYBOT_PUBLIC_URL",
		"RELAYBOT_PLUGIN_RUNNER_URL",
	} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	cfg, err := config.LoadWith(config.LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	// Port 0 keeps the test independent of whatever else runs on this machine.
	cfg.ListenAddr = "127.0.0.1:0"
	t.Setenv("RELAYBOT_SHUTDOWN_TOKEN", "test-shutdown-token")

	done := make(chan error, 1)
	go func() { done <- RunHost(context.Background(), cfg) }()

	runtimePath := filepath.Join(cfg.DataDir, "runtime.json")
	info := waitRuntimeInfo(t, runtimePath)
	if info.Listen == "" {
		t.Fatal("runtime.json listen is empty")
	}
	if info.PID != os.Getpid() {
		t.Fatalf("runtime.json pid = %d, want %d", info.PID, os.Getpid())
	}
	if !info.SetupRequired {
		t.Fatal("fresh install should report setup_required=true")
	}
	if info.StartedAt.IsZero() {
		t.Fatal("runtime.json started_at is zero")
	}

	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{Proxy: nil},
	}
	waitHealthy(t, client, info.Listen)

	// A missing header is rejected without stopping the host.
	request, err := http.NewRequest(http.MethodPost, "http://"+info.Listen+"/internal/shutdown", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("shutdown without token: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("shutdown without token status = %d, want 403", response.StatusCode)
	}

	request, err = http.NewRequest(http.MethodPost, "http://"+info.Listen+"/internal/shutdown", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-RelayBot-Shutdown-Token", "test-shutdown-token")
	response, err = client.Do(request)
	if err != nil {
		t.Fatalf("shutdown with token: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusAccepted {
		t.Fatalf("shutdown status = %d, want 202", response.StatusCode)
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunHost returned: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("RunHost did not shut down after the internal shutdown request")
	}

	if _, err := os.Stat(runtimePath); !os.IsNotExist(err) {
		t.Fatalf("runtime.json should be removed after graceful shutdown, stat err = %v", err)
	}
}

func waitRuntimeInfo(t *testing.T, path string) runtimeInfo {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			var info runtimeInfo
			if err := json.Unmarshal(data, &info); err != nil {
				t.Fatalf("parse runtime.json: %v", err)
			}
			return info
		}
		if !os.IsNotExist(err) {
			t.Fatalf("read runtime.json: %v", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("runtime.json was not written")
	return runtimeInfo{}
}

func waitHealthy(t *testing.T, client *http.Client, listen string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get("http://" + listen + "/healthz")
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("panel did not become healthy")
}
