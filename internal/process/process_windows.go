//go:build windows

package process

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type Job struct {
	handle windows.Handle
	once   sync.Once
}

func NewJob(memoryLimitBytes uint64) (*Job, error) {
	handle, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if memoryLimitBytes > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
		info.ProcessMemoryLimit = uintptr(memoryLimitBytes)
	}
	if _, err := windows.SetInformationJobObject(
		handle,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("configure job object: %w", err)
	}
	return &Job{handle: handle}, nil
}

func (j *Job) Assign(pid int) error {
	if j == nil || j.handle == 0 {
		return errors.New("job object is closed")
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		return fmt.Errorf("open process %d for job assignment: %w", pid, err)
	}
	defer windows.CloseHandle(process)
	if err := windows.AssignProcessToJobObject(j.handle, process); err != nil {
		return fmt.Errorf("assign process %d to job: %w", pid, err)
	}
	return nil
}

func (j *Job) Close() error {
	if j == nil {
		return nil
	}
	var closeErr error
	j.once.Do(func() {
		if j.handle != 0 {
			closeErr = windows.CloseHandle(j.handle)
			j.handle = 0
		}
	})
	return closeErr
}

type Identity struct {
	PID          uint32
	CreationTime uint64
	Executable   string
}

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procQueryFullProcessImage = kernel32.NewProc("QueryFullProcessImageNameW")
)

func Identify(pid int) (Identity, error) {
	if pid <= 0 {
		return Identity{}, errors.New("invalid process ID")
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return Identity{}, fmt.Errorf("open process %d: %w", pid, err)
	}
	defer windows.CloseHandle(handle)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(handle, &creation, &exit, &kernel, &user); err != nil {
		return Identity{}, fmt.Errorf("read process times: %w", err)
	}
	buffer := make([]uint16, windows.MAX_PATH)
	size := uint32(len(buffer))
	result, _, callErr := procQueryFullProcessImage.Call(
		uintptr(handle),
		0,
		uintptr(unsafe.Pointer(&buffer[0])),
		uintptr(unsafe.Pointer(&size)),
	)
	if result == 0 {
		return Identity{}, fmt.Errorf("query process image: %w", callErr)
	}
	return Identity{
		PID:          uint32(pid),
		CreationTime: uint64(creation.HighDateTime)<<32 | uint64(creation.LowDateTime),
		Executable:   windows.UTF16ToString(buffer[:size]),
	}, nil
}

func (i Identity) Matches(other Identity) bool {
	return i.PID == other.PID &&
		i.CreationTime == other.CreationTime &&
		i.Executable != "" && other.Executable != "" &&
		strings.EqualFold(filepath.Clean(i.Executable), filepath.Clean(other.Executable))
}

func IsAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 0)
	return err == nil && status == uint32(windows.WAIT_TIMEOUT)
}

func KillExact(identity Identity) error {
	current, err := Identify(int(identity.PID))
	if err != nil {
		if errors.Is(err, windows.ERROR_INVALID_PARAMETER) || errors.Is(err, windows.ERROR_NOT_FOUND) {
			return nil
		}
		return err
	}
	if !current.Matches(identity) {
		return fmt.Errorf("refuse to terminate PID %d: process identity changed", identity.PID)
	}
	handle, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, identity.PID)
	if err != nil {
		return fmt.Errorf("open exact process for termination: %w", err)
	}
	defer windows.CloseHandle(handle)
	if err := windows.TerminateProcess(handle, 1); err != nil {
		return fmt.Errorf("terminate process: %w", err)
	}
	status, waitErr := windows.WaitForSingleObject(handle, 5000)
	if waitErr != nil {
		return waitErr
	}
	if status == uint32(windows.WAIT_TIMEOUT) {
		return errors.New("process did not exit within five seconds")
	}
	return nil
}

// ProcessIDsByPath lists the live processes whose executable image is path.
// The comparison is case-insensitive and ignores short/long path spelling
// differences that Windows does not normalise. The caller's own process is
// never included.
func ProcessIDsByPath(path string) ([]int, error) {
	target := strings.TrimSpace(path)
	if target == "" {
		return nil, errors.New("empty executable path")
	}
	target = filepath.Clean(target)
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("snapshot processes: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	self := uint32(windows.GetCurrentProcessId())
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return nil, fmt.Errorf("enumerate processes: %w", err)
	}
	var pids []int
	for {
		if entry.ProcessID != 0 && entry.ProcessID != self {
			if identity, idErr := Identify(int(entry.ProcessID)); idErr == nil &&
				strings.EqualFold(identity.Executable, target) {
				pids = append(pids, int(entry.ProcessID))
			}
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, fmt.Errorf("enumerate processes: %w", err)
		}
	}
	return pids, nil
}

// Processes returns an identity for every live process the caller can query.
// Processes that have already exited or that cannot be queried are skipped.
func Processes() ([]Identity, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, fmt.Errorf("snapshot processes: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return nil, fmt.Errorf("enumerate processes: %w", err)
	}
	var identities []Identity
	for {
		if entry.ProcessID != 0 {
			if identity, idErr := Identify(int(entry.ProcessID)); idErr == nil {
				identities = append(identities, identity)
			}
		}
		if err := windows.Process32Next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return nil, fmt.Errorf("enumerate processes: %w", err)
		}
	}
	return identities, nil
}

// KillTree terminates pid together with every descendant. It is the fallback
// used when a Job Object cannot be relied on: taskkill walks the live
// parent/child relationship, so a plugin's own child processes (for example a
// platform core) are removed too. A process that is already gone is a
// success.
func KillTree(pid int) error {
	if pid <= 0 {
		return nil
	}
	if !IsAlive(pid) {
		return nil
	}
	cmd := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	ConfigureHidden(cmd)
	output, err := cmd.CombinedOutput()
	if err != nil && IsAlive(pid) {
		// taskkill is the only tree walk available; if it failed, at least
		// terminate the process itself so the caller is not left with a live
		// direct child. The final wait below reports whether even that worked.
		if handle, openErr := windows.OpenProcess(
			windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(pid)); openErr == nil {
			_ = windows.TerminateProcess(handle, 1)
			_ = windows.CloseHandle(handle)
		}
		if IsAlive(pid) {
			message := strings.TrimSpace(string(output))
			if message == "" {
				message = err.Error()
			}
			return fmt.Errorf("kill process tree %d: %s", pid, message)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !IsAlive(pid) {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return fmt.Errorf("process %d did not exit after taskkill", pid)
}

func ConfigureHidden(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &windows.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

// ConfigureSuspendedHidden prepares a process to start without executing any
// plugin code until ResumeThreads has assigned it to the required Job Object.
func ConfigureSuspendedHidden(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	ConfigureHidden(cmd)
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_SUSPENDED
}

// ResumeThreads resumes every thread belonging to a process created with
// CREATE_SUSPENDED. Thread enumeration avoids relying on exec.Cmd exposing the
// Windows primary-thread handle, which it intentionally does not do.
func ResumeThreads(pid int) error {
	if pid <= 0 {
		return errors.New("invalid process ID")
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot process threads: %w", err)
	}
	defer windows.CloseHandle(snapshot)

	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	if err := windows.Thread32First(snapshot, &entry); err != nil {
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return fmt.Errorf("process %d has no resumable thread", pid)
		}
		return fmt.Errorf("enumerate process threads: %w", err)
	}
	var resumed int
	for {
		if entry.OwnerProcessID == uint32(pid) {
			thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
			if openErr != nil {
				return fmt.Errorf("open thread %d: %w", entry.ThreadID, openErr)
			}
			previous, resumeErr := windows.ResumeThread(thread)
			_ = windows.CloseHandle(thread)
			if resumeErr != nil {
				return fmt.Errorf("resume thread %d: %w", entry.ThreadID, resumeErr)
			}
			if previous != 0 {
				resumed++
			}
		}
		if err := windows.Thread32Next(snapshot, &entry); err != nil {
			if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
				break
			}
			return fmt.Errorf("enumerate process threads: %w", err)
		}
	}
	if resumed == 0 {
		return fmt.Errorf("process %d remained suspended", pid)
	}
	return nil
}

func ConstantTimeEqualPaths(left, right string) bool {
	a, errA := syscall.UTF16FromString(left)
	b, errB := syscall.UTF16FromString(right)
	if errA != nil || errB != nil || len(a) != len(b) {
		return false
	}
	var different uint16
	for index := range a {
		different |= a[index] ^ b[index]
	}
	return different == 0
}
