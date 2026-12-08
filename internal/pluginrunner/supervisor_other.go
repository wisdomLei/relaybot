//go:build !windows

package pluginrunner

import (
	"log/slog"
	"os/exec"
)

// terminateChildTrees is false outside Windows: the runner keeps exactly the
// shutdown behaviour it had before the Windows lifecycle fix.
const terminateChildTrees = false

// configureHidden is a no-op outside Windows: there is no console window to
// hide, and the start behaviour of supervised children stays exactly as it was.
func configureHidden(*exec.Cmd) {}

// childGroup has no kernel equivalent outside Windows. Children keep the exact
// start and stop behaviour they had before the Windows lifecycle fix.
type childGroup struct{}

func newChildGroup(*slog.Logger) *childGroup    { return &childGroup{} }
func (*childGroup) prepareChild(cmd *exec.Cmd)  { configureHidden(cmd) }
func (*childGroup) attachChild(*exec.Cmd) error { return nil }
func (*childGroup) close()                      {}

func terminateTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func staleProcesses(*GuardSpec, map[int]bool) ([]int, error) { return nil, nil }

func killStaleInstances(*slog.Logger, []int) error { return nil }

func portInUse(string) bool { return false }
