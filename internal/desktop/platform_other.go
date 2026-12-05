//go:build !windows

package desktop

import (
	"errors"
	"os/exec"
)

func configureChild(*exec.Cmd, bool) {}

func interruptChildProcess(*exec.Cmd) error {
	return errors.New("graceful child interrupt is only implemented on Windows")
}

func killChildProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func openURLDefault(target string) error { return errors.New("desktop shell requires Windows") }
func openPathDefault(string) error       { return errors.New("desktop shell requires Windows") }
func notifyError(string, string)         {}
func installConsoleHandler(func()) func() {
	return func() {}
}
