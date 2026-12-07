//go:build windows

package pluginrunner

import (
	"os/exec"

	"relaybot/internal/process"
)

// configureHidden starts a supervised child without a visible console window.
//
// The runner is a console-subsystem executable, so a plugin or adapter built as
// a console application (historian, ai, the Golem adapter, ...) would otherwise
// open its own black window for every start. Reuse the host's Windows
// implementation so pluginrunner, desktop and engine agree on the flags
// (HideWindow + CREATE_NO_WINDOW).
func configureHidden(cmd *exec.Cmd) {
	process.ConfigureHidden(cmd)
}
