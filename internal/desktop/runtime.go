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
	runtime, err := ReadRuntime(dataDir)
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
