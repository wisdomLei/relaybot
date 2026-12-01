//go:build darwin

package process

import (
	"errors"
	"fmt"
	"os/exec"

	"golang.org/x/sys/unix"
)

// SZOMB is XNU's "zombie" process state (sys/proc.h). It is not exported by
// x/sys/unix, so it is defined here.
const szomb = 5

type Identity struct {
	PID          uint32
	CreationTime uint64
	Executable   string
}

// Identify uses kern.proc.pid for the start time. macOS does not expose a
// portable equivalent of /proc/<pid>/exe through x/sys/unix; when the pathname
// lookup is unavailable the executable is left empty and identity matching
// falls back to PID plus start time.
func Identify(pid int) (Identity, error) {
	if pid <= 0 {
		return Identity{}, errors.New("invalid process ID")
	}
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return Identity{}, fmt.Errorf("read process %d info: %w", pid, err)
	}
	start := uint64(info.Proc.P_starttime.Sec)*1_000_000 + uint64(info.Proc.P_starttime.Usec)
	executable, _ := unix.SysctlArgs("kern.proc.pathname", pid)
	return Identity{
		PID:          uint32(pid),
		CreationTime: start,
		Executable:   executable,
	}, nil
}

func processState(pid int) (byte, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return 0, err
	}
	if info.Proc.P_stat == szomb {
		return 'Z', nil
	}
	return 'R', nil
}

// setParentDeath has no macOS equivalent of Linux's Pdeathsig. Orphan cleanup
// relies on the supervisor's explicit kill path.
func setParentDeath(*exec.Cmd) {}
