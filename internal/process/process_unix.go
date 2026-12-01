//go:build linux || darwin

package process

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Job is the Unix counterpart of a Windows Job Object. Unix has no kernel
// object with the same semantics, so the platform layer approximates it:
// managed children are started in their own process group (Setpgid) and the
// group is killed when the Job closes. Assign only records the pid; Close
// terminates the group so a stopped plugin cannot leave orphan children.
type Job struct {
	mu     sync.Mutex
	pid    int
	closed bool
}

func NewJob(uint64) (*Job, error) { return &Job{}, nil }

func (j *Job) Assign(pid int) error {
	if j == nil {
		return errors.New("job is nil")
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return errors.New("job object is closed")
	}
	j.pid = pid
	return nil
}

func (j *Job) Close() error {
	if j == nil {
		return nil
	}
	j.mu.Lock()
	pid := j.pid
	j.pid = 0
	j.closed = true
	j.mu.Unlock()
	if pid > 0 {
		killGroup(pid)
	}
	return nil
}

// killGroup signals the whole process group first, then the leader as a
// fallback for processes that were not started with Setpgid.
func killGroup(pid int) {
	if pid <= 0 {
		return
	}
	if err := unix.Kill(-pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		_ = unix.Kill(pid, unix.SIGKILL)
	}
}

func IsAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

func KillExact(identity Identity) error {
	current, err := Identify(int(identity.PID))
	if err != nil {
		return nil // already gone
	}
	if !current.Matches(identity) {
		return fmt.Errorf("refuse to terminate PID %d: process identity changed", identity.PID)
	}
	killGroup(int(identity.PID))
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if exited(int(identity.PID)) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("process did not exit within five seconds")
}

// exited treats a zombie as exited: the process has terminated, but its parent
// has not called wait yet. Without this, KillExact would wait the full grace
// period for a process that is already dead.
func exited(pid int) bool {
	if !IsAlive(pid) {
		return true
	}
	state, err := processState(pid)
	return err == nil && state == 'Z'
}

// ConfigureHidden creates a new process group. On Unix there is no visible
// console to hide, so the Windows hidden-window flags have no equivalent.
func ConfigureHidden(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	setParentDeath(cmd)
}

// ConfigureSuspendedHidden has no suspension on Unix: creating a stopped
// process without ptrace is not portable. The process is started normally and
// its identity is verified immediately afterwards; PID reuse is guarded by the
// start time recorded in Identity.
func ConfigureSuspendedHidden(cmd *exec.Cmd) {
	ConfigureHidden(cmd)
}

// ResumeThreads is a no-op on Unix because nothing was suspended.
func ResumeThreads(pid int) error {
	if pid <= 0 {
		return errors.New("invalid process ID")
	}
	return nil
}

func ConstantTimeEqualPaths(left, right string) bool {
	a := []byte(filepath.Clean(left))
	b := []byte(filepath.Clean(right))
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}

// Matches compares PID plus start time. Start time is what makes the identity
// survive PID reuse: a recycled PID has a different start time. The executable
// path is only compared when the platform can report it.
func (i Identity) Matches(other Identity) bool {
	if i.PID != other.PID || i.CreationTime == 0 || other.CreationTime == 0 {
		return false
	}
	if i.CreationTime != other.CreationTime {
		return false
	}
	if i.Executable == "" || other.Executable == "" {
		return true
	}
	return filepath.Clean(i.Executable) == filepath.Clean(other.Executable)
}
