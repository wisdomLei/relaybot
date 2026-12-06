package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ErrNoRuntime means <data>/runtime.json does not exist.
var ErrNoRuntime = errors.New("no runtime.json")

// ErrStaleRuntime means runtime.json exists but /healthz did not answer.
var ErrStaleRuntime = errors.New("runtime.json is stale")

// readRuntime is ReadRuntime, swapped by tests to count attempts.
var readRuntime = ReadRuntime

const (
	// runtimeReadAttempts counts the first read plus two short retries. A live
	// host replaces runtime.json with a temp file and a rename; on Windows a
	// concurrent read can briefly fail with a sharing violation.
	runtimeReadAttempts = 3
	// runtimeReadRetryDelay stays short: this only covers a rename window, not
	// a host that is still starting.
	runtimeReadRetryDelay = 75 * time.Millisecond
)

// Runtime mirrors <data>/runtime.json as written by the host.
type Runtime struct {
	PID           int
	Listen        string
	StartedAt     string
	SetupRequired bool
}

// ReadRuntime parses <dataDir>/runtime.json. started_at is accepted as a JSON
// string (the contract) or left raw for forward compatibility.
func ReadRuntime(dataDir string) (Runtime, error) {
	path := filepath.Join(dataDir, "runtime.json")
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Runtime{}, fmt.Errorf("%w: %s", ErrNoRuntime, path)
	}
	if err != nil {
		return Runtime{}, fmt.Errorf("read %s: %w", path, err)
	}
	var decoded struct {
		PID           int             `json:"pid"`
		Listen        string          `json:"listen"`
		StartedAt     json.RawMessage `json:"started_at"`
		SetupRequired bool            `json:"setup_required"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return Runtime{}, fmt.Errorf("parse %s: %w", path, err)
	}
	runtime := Runtime{
		PID:           decoded.PID,
		Listen:        strings.TrimSpace(decoded.Listen),
		SetupRequired: decoded.SetupRequired,
	}
	if len(decoded.StartedAt) > 0 {
		value := strings.TrimSpace(string(decoded.StartedAt))
		value = strings.Trim(value, `"`)
		runtime.StartedAt = value
	}
	if runtime.Listen == "" {
		return Runtime{}, fmt.Errorf("%s: listen is empty", path)
	}
	return runtime, nil
}

// AttachRuntime returns the running instance described by dataDir when its
// /healthz endpoint is healthy. The returned URL is the browser entry point.
func AttachRuntime(ctx context.Context, dataDir string) (Runtime, string, error) {
	runtime, err := attachRuntimeInfo(ctx, dataDir)
	if err != nil {
		return Runtime{}, "", err
	}
	if err := CheckHealth(ctx, runtime.Listen); err != nil {
		return Runtime{}, "", fmt.Errorf("%w: %v", ErrStaleRuntime, err)
	}
	target, err := PanelURL(runtime.Listen)
	if err != nil {
		return Runtime{}, "", err
	}
	return runtime, target, nil
}

// attachRuntimeInfo reads runtime.json, retrying transient read failures twice.
// A missing file (ErrNoRuntime) means no host is running and is returned at
// once; staleness is decided by the health check, not here. Retries stay
// silent: only the final error reaches the caller's single log line.
func attachRuntimeInfo(ctx context.Context, dataDir string) (Runtime, error) {
	var lastErr error
	for attempt := 0; attempt < runtimeReadAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return Runtime{}, ctx.Err()
			case <-time.After(runtimeReadRetryDelay):
			}
		}
		runtime, err := readRuntime(dataDir)
		if err == nil {
			return runtime, nil
		}
		if errors.Is(err, ErrNoRuntime) {
			return Runtime{}, err
		}
		lastErr = err
	}
	return Runtime{}, lastErr
}

// CheckHealth probes GET /healthz on an explicit listen address.
func CheckHealth(ctx context.Context, listen string) error {
	base, err := PanelURL(listen)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 2 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/healthz", nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 256))
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("/healthz returned %s", response.Status)
	}
	if text := strings.TrimSpace(string(body)); text != "" && text != "ok" {
		return fmt.Errorf("/healthz returned %q", text)
	}
	return nil
}
