package app

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// runtimeInfo is the non-secret content of <data>/runtime.json. A supervisor or
// the desktop shell can read it to find the actual panel address (useful when
// RELAYBOT_LISTEN=auto chose a port) and to know whether first-run setup is
// still pending.
type runtimeInfo struct {
	PID           int       `json:"pid"`
	Listen        string    `json:"listen"`
	StartedAt     time.Time `json:"started_at"`
	SetupRequired bool      `json:"setup_required"`
}

// writeRuntimeInfo writes the file atomically: a temp file in the same
// directory is renamed over the target, so a reader never sees a partial JSON
// document.
func writeRuntimeInfo(path string, info runtimeInfo) error {
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal runtime info: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, ".runtime-*.json")
	if err != nil {
		return fmt.Errorf("create runtime info temp file: %w", err)
	}
	tempName := temp.Name()
	cleanup := func() { _ = os.Remove(tempName) }
	defer cleanup()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write runtime info: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("close runtime info: %w", err)
	}
	if err := os.Rename(tempName, path); err != nil {
		return fmt.Errorf("replace runtime info: %w", err)
	}
	return nil
}
