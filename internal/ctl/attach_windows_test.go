//go:build windows

package ctl

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// The shipped 1.2.4 build asked kernel32 for handle -12 when it meant -11, so
// `ctl ... --json > out 2> err` wrote its JSON into err. Pin both selectors to
// the syscall package's values: an off-by-one fails here, not in production.
func TestStdHandleSelectorsMatchSyscall(t *testing.T) {
	out, errh := stdOutputHandle, stdErrorHandle
	if got := int32(out); got != syscall.STD_OUTPUT_HANDLE {
		t.Fatalf("stdOutputHandle = %d, want STD_OUTPUT_HANDLE %d", got, syscall.STD_OUTPUT_HANDLE)
	}
	if got := int32(errh); got != syscall.STD_ERROR_HANDLE {
		t.Fatalf("stdErrorHandle = %d, want STD_ERROR_HANDLE %d", got, syscall.STD_ERROR_HANDLE)
	}
	if out == errh {
		t.Fatal("stdout and stderr selectors must differ")
	}
}

const attachHelperEnv = "RELAYBOT_CTL_ATTACH_HELPER"

// TestAttachConsoleKeepsRedirectedStreams re-executes the test binary with both
// streams redirected to files, the way `ctl --json > out 2> err` and
// Start-Process -RedirectStandardOutput/-RedirectStandardError do. attachConsole
// must leave those handles alone: the JSON has to stay on stdout and stderr has
// to stay empty.
func TestAttachConsoleKeepsRedirectedStreams(t *testing.T) {
	if os.Getenv(attachHelperEnv) == "1" {
		attachConsole()
		fmt.Fprintln(os.Stdout, `{"ok":true}`)
		fmt.Fprintln(os.Stderr, "helper-stderr")
		os.Exit(0)
	}

	dir := t.TempDir()
	stdoutPath := filepath.Join(dir, "stdout.txt")
	stderrPath := filepath.Join(dir, "stderr.txt")
	stdoutFile, err := os.Create(stdoutPath)
	if err != nil {
		t.Fatalf("create stdout file: %v", err)
	}
	defer stdoutFile.Close()
	stderrFile, err := os.Create(stderrPath)
	if err != nil {
		t.Fatalf("create stderr file: %v", err)
	}
	defer stderrFile.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestAttachConsoleKeepsRedirectedStreams$")
	cmd.Env = append(os.Environ(), attachHelperEnv+"=1")
	cmd.Stdout = stdoutFile
	cmd.Stderr = stderrFile
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper process: %v", err)
	}

	stdoutBytes, err := os.ReadFile(stdoutPath)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	stderrBytes, err := os.ReadFile(stderrPath)
	if err != nil {
		t.Fatalf("read stderr: %v", err)
	}
	var document map[string]any
	if err := json.Unmarshal(stdoutBytes, &document); err != nil {
		t.Fatalf("stdout is not JSON (%q): %v; stderr=%q", stdoutBytes, err, stderrBytes)
	}
	if document["ok"] != true {
		t.Fatalf("stdout JSON = %v, want ok=true", document)
	}
	if got, want := string(stderrBytes), "helper-stderr\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}
