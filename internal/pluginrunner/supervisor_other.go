//go:build !windows

package pluginrunner

import "os/exec"

// configureHidden is a no-op outside Windows: there is no console window to
// hide, and the start behaviour of supervised children stays exactly as it was.
func configureHidden(*exec.Cmd) {}
