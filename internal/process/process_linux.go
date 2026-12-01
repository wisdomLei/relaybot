//go:build linux

package process

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

type Identity struct {
	PID          uint32
	CreationTime uint64
	Executable   string
}

// Identify reads the process start time from /proc/<pid>/stat and the resolved
// executable from /proc/<pid>/exe. Start time (field 22, clock ticks since
// boot) is the stable part: it distinguishes a reused PID from the original
// process.
func Identify(pid int) (Identity, error) {
	if pid <= 0 {
		return Identity{}, errors.New("invalid process ID")
	}
	_, startTime, err := readProcStat(pid)
	if err != nil {
		return Identity{}, fmt.Errorf("read process %d stat: %w", pid, err)
	}
	executable, _ := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	return Identity{
		PID:          uint32(pid),
		CreationTime: startTime,
		Executable:   executable,
	}, nil
}

func processState(pid int) (byte, error) {
	state, _, err := readProcStat(pid)
	return state, err
}

// readProcStat parses /proc/<pid>/stat. The comm field is wrapped in
// parentheses and may itself contain spaces or parentheses, so fields are
// split after the last ')' instead of naively by whitespace.
func readProcStat(pid int) (byte, uint64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, err
	}
	close := strings.LastIndexByte(string(raw), ')')
	if close < 0 || close+1 >= len(raw) {
		return 0, 0, errors.New("malformed process stat")
	}
	fields := strings.Fields(string(raw[close+1:]))
	// fields[0] is the state (field 3 in proc(5)).
	if len(fields) <= 19 {
		return 0, 0, errors.New("short process stat")
	}
	startTime, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("parse process start time: %w", err)
	}
	return fields[0][0], startTime, nil
}

// setParentDeath makes Linux send SIGKILL to the child if the host dies
// without an orderly shutdown. macOS has no equivalent; there the supervisor's
// explicit kill path is the only cleanup.
func setParentDeath(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
}
