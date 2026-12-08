//go:build windows

package pluginrunner

import (
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/internal/process"
)

// terminateChildTrees reports that this platform has a Job Object and a
// process-tree kill, so Shutdown can clean up the runner's children.
const terminateChildTrees = true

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

// childGroup owns the Job Object that holds every process this runner starts.
//
// KILL_ON_JOB_CLOSE is the primary cleanup guarantee: the runner is the only
// holder of the job handle, so a normal exit, a panic, or TerminateProcess all
// close the handle and Windows kills every process still in the job - including
// grandchildren such as a platform core that an adapter spawned, because a
// child inherits its parent's job membership. The shell separately keeps the
// runner in its own job, so this works even when the runner is killed hard.
//
// taskkill /T /F remains the fallback for the cases a job cannot cover: a child
// that broke away from the job, or a Job Object that could not be created.
type childGroup struct {
	logger *slog.Logger
	job    *process.Job
	once   sync.Once
}

func newChildGroup(logger *slog.Logger) *childGroup {
	group := &childGroup{logger: logger}
	job, err := process.NewJob(0)
	if err != nil {
		// A runner without a job still cleans up through terminateTree.
		logger.Error("create plugin job object; relying on taskkill fallback", "error", err)
		return group
	}
	group.job = job
	return group
}

// prepareChild marks the child to start suspended when a job is available, so
// the process cannot spawn grandchildren before it is assigned to the job.
func (g *childGroup) prepareChild(cmd *exec.Cmd) {
	if g != nil && g.job != nil {
		process.ConfigureSuspendedHidden(cmd)
		return
	}
	configureHidden(cmd)
}

// attachChild assigns a freshly started child to the job and resumes it. It is
// a no-op when the job is unavailable.
func (g *childGroup) attachChild(cmd *exec.Cmd) error {
	if g == nil || g.job == nil || cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	// The process is still suspended, so assigning it now means it cannot have
	// started a grandchild outside the job in the meantime. If assignment is
	// refused (for example by a nested-job policy), resume anyway: the taskkill
	// tree kill remains the cleanup path and a plugin must still start.
	if err := g.job.Assign(pid); err != nil {
		g.logger.Warn("assign plugin child to job; falling back to taskkill", "pid", pid, "error", err)
	}
	if err := process.ResumeThreads(pid); err != nil {
		return fmt.Errorf("resume child %d: %w", pid, err)
	}
	return nil
}

// close kills everything left in the job by closing the handle. Safe to call
// more than once.
func (g *childGroup) close() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		if g.job == nil {
			return
		}
		if err := g.job.Close(); err != nil {
			g.logger.Warn("close plugin job object", "error", err)
		}
	})
}

// terminateTree force-kills a process and its descendants.
func terminateTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return process.KillTree(cmd.Process.Pid)
}

// staleProcesses returns pids that match a guard hint but are not managed by
// this supervisor. A stale instance is another adapter/plugin (or one of its
// private executables) left behind by an earlier host or runner generation.
//
// Matching rules, in order:
//   - the image path equals one of guard.Paths;
//   - the image path is below guard.Root and its base name equals one of
//     guard.Names. Root is the installed package instance directory, so an
//     executable left behind by an older version directory is still caught.
func staleProcesses(guard *GuardSpec, managed map[int]bool) ([]int, error) {
	if guard == nil {
		return nil, nil
	}
	root := ""
	if strings.TrimSpace(guard.Root) != "" {
		if absolute, err := filepath.Abs(guard.Root); err == nil {
			root = filepath.Clean(absolute)
		}
	}
	names := make(map[string]bool, len(guard.Names))
	for _, name := range guard.Names {
		if name = strings.TrimSpace(name); name != "" {
			names[strings.ToLower(name)] = true
		}
	}
	self := os.Getpid()
	seen := make(map[int]bool)
	var stale []int
	for _, path := range guard.Paths {
		absolute, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		pids, err := process.ProcessIDsByPath(absolute)
		if err != nil {
			return nil, err
		}
		for _, pid := range pids {
			if pid != self && !seen[pid] && !managed[pid] {
				seen[pid] = true
				stale = append(stale, pid)
			}
		}
	}
	if root != "" && len(names) > 0 {
		// One pass over every process also catches executables left behind by
		// an older installed version directory, whose absolute path differs.
		identities, err := process.Processes()
		if err != nil {
			return nil, err
		}
		for _, identity := range identities {
			pid := int(identity.PID)
			if pid == self || seen[pid] || managed[pid] || identity.Executable == "" {
				continue
			}
			image := filepath.Clean(identity.Executable)
			if !names[strings.ToLower(filepath.Base(image))] || !pathWithin(root, image) {
				continue
			}
			seen[pid] = true
			stale = append(stale, pid)
		}
	}
	return stale, nil
}

// pathWithin reports whether target is inside root.
func pathWithin(root, target string) bool {
	relative, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// killStaleInstances removes leftover processes before a new instance starts.
// The kill walks the whole tree, so a stale adapter's private core goes with it.
// If a process survives the tree kill the start is refused: a duplicate
// instance that keeps fighting over the same registration or port is worse than
// no instance at all.
func killStaleInstances(logger *slog.Logger, pids []int) error {
	for _, pid := range pids {
		logger.Warn("terminating stale plugin instance before start", "pid", pid)
		if err := process.KillTree(pid); err != nil {
			return fmt.Errorf("stale plugin instance pid %d: %w", pid, err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var alive []int
		for _, pid := range pids {
			if process.IsAlive(pid) {
				alive = append(alive, pid)
			}
		}
		if len(alive) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("stale plugin instance pid %v is still running", alive)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// portInUse reports whether the loopback port is already taken. Binding the
// exact address a fixed-port child will use is the same test the child faces,
// and it avoids Windows' dialect of refused-connection errors (which do not
// compare equal to syscall.ECONNREFUSED).
func portInUse(port string) bool {
	port = strings.TrimSpace(port)
	if port == "" {
		return false
	}
	listener, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		return true
	}
	_ = listener.Close()
	return false
}
