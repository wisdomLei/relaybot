//go:build !windows

package desktop

import (
	"errors"
	"log/slog"
	"os/exec"
)

// childGroup has no kernel equivalent outside Windows. Children keep the exact
// start and stop behaviour they had before the Windows lifecycle fix.
type childGroup struct{}

func newChildGroup(*slog.Logger) *childGroup { return &childGroup{} }

func (*childGroup) prepareChild(cmd *exec.Cmd, newProcessGroup bool) {
	configureChild(cmd, newProcessGroup)
}

func (*childGroup) attachChild(*exec.Cmd) error { return nil }
func (*childGroup) close()                      {}

func configureChild(*exec.Cmd, bool) {}

func interruptChildProcess(*exec.Cmd) error {
	return errors.New("graceful child interrupt is only implemented on Windows")
}

func killChildTree(cmd *exec.Cmd) error {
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
