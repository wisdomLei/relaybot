//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"

	"golang.org/x/sys/windows"

	"github.com/wisdomLei/relaybot/internal/process"
)

var (
	kernel32DLL            = windows.NewLazySystemDLL("kernel32.dll")
	procSetConsoleCtrl     = kernel32DLL.NewProc("SetConsoleCtrlHandler")
	consoleHandlerMu       sync.Mutex
	consoleHandlerCallback uintptr
)

// childGroup owns the Job Object that collects the shell's children (host and
// runner). KILL_ON_JOB_CLOSE means the runner - and everything the runner
// started, including an adapter's platform core - dies with the shell, even
// when the shell is terminated without running its shutdown path.
type childGroup struct {
	logger *slog.Logger
	job    *process.Job
	once   sync.Once
}

func newChildGroup(logger *slog.Logger) *childGroup {
	if logger == nil {
		logger = slog.Default()
	}
	group := &childGroup{logger: logger}
	job, err := process.NewJob(0)
	if err != nil {
		// Without a job the shell still force-kills the runner's tree through
		// taskkill; a hard shell exit would lose that fallback, so log loudly.
		logger.Error("create shell job object; relying on taskkill fallback", "error", err)
		return group
	}
	group.job = job
	return group
}

// prepareChild marks the child to start suspended when a job is available, so
// the process cannot spawn children before it is assigned to the job.
func (g *childGroup) prepareChild(cmd *exec.Cmd, newProcessGroup bool) {
	if g != nil && g.job != nil {
		process.ConfigureSuspendedHidden(cmd)
		if newProcessGroup {
			cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP
		}
		return
	}
	configureChild(cmd, newProcessGroup)
}

// attachChild assigns a freshly started child to the job and resumes it.
func (g *childGroup) attachChild(cmd *exec.Cmd) error {
	if g == nil || g.job == nil || cmd == nil || cmd.Process == nil {
		return nil
	}
	pid := cmd.Process.Pid
	if err := g.job.Assign(pid); err != nil {
		// Nested job assignment can be refused by unusual launchers. The child
		// is suspended and must run regardless; fall back to the taskkill tree
		// kill for cleanup instead of failing host/runner startup.
		g.logger.Warn("assign child to job; falling back to taskkill", "pid", pid, "error", err)
	}
	if err := process.ResumeThreads(pid); err != nil {
		return fmt.Errorf("resume child %d: %w", pid, err)
	}
	return nil
}

func (g *childGroup) close() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		if g.job == nil {
			return
		}
		if err := g.job.Close(); err != nil {
			g.logger.Warn("close shell job object", "error", err)
		}
	})
}

// killChildTree force-kills a child and every process it started. It is the
// fallback when the Job Object is unavailable or a child broke away from it.
func killChildTree(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	return process.KillTree(cmd.Process.Pid)
}

// configureChild starts the child without a visible console window. Children
// that should receive a CTRL_BREAK are also placed in their own process group.
func configureChild(cmd *exec.Cmd, newProcessGroup bool) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &windows.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
	if newProcessGroup {
		cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP
	}
}

// interruptChildProcess asks a child in its own process group to stop
// gracefully. It fails when the desktop process has no console to deliver the
// event from; callers then fall back to TerminateProcess.
func interruptChildProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return errors.New("process is not running")
	}
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(cmd.Process.Pid))
}

// openURLDefault opens a URL with the user's default browser.
func openURLDefault(target string) error {
	return shellOpen(target)
}

// openPathDefault opens a file or directory with the shell default handler.
func openPathDefault(path string) error {
	return shellOpen(path)
}

func shellOpen(target string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	if err := windows.ShellExecute(0, verb, file, nil, nil, windows.SW_SHOWNORMAL); err != nil {
		return fmt.Errorf("shell open %s: %w", target, err)
	}
	return nil
}

// notifyError shows a native message box. The shell is often launched from
// Explorer, where stderr is invisible.
func notifyError(title, message string) {
	text, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return
	}
	caption, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	_, _ = windows.MessageBox(0, text, caption, windows.MB_OK|windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}

// installConsoleHandler registers a handler for Ctrl+C, console close, logoff
// and shutdown. onSignal runs on the handler thread and may block while the
// main loop shuts children down (Windows allows about five seconds for close
// events).
func installConsoleHandler(onSignal func()) func() {
	if onSignal == nil {
		return func() {}
	}
	consoleHandlerMu.Lock()
	defer consoleHandlerMu.Unlock()
	if consoleHandlerCallback != 0 {
		return func() {}
	}
	callback := windows.NewCallback(func(controlType uint32) uintptr {
		switch controlType {
		case windows.CTRL_C_EVENT, windows.CTRL_BREAK_EVENT, windows.CTRL_CLOSE_EVENT,
			windows.CTRL_LOGOFF_EVENT, windows.CTRL_SHUTDOWN_EVENT:
			onSignal()
			return 1
		}
		return 0
	})
	consoleHandlerCallback = callback
	result, _, callErr := procSetConsoleCtrl.Call(callback, 1)
	if result == 0 {
		consoleHandlerCallback = 0
		_ = callErr
		return func() {}
	}
	return func() {
		consoleHandlerMu.Lock()
		defer consoleHandlerMu.Unlock()
		if consoleHandlerCallback == 0 {
			return
		}
		_, _, _ = procSetConsoleCtrl.Call(consoleHandlerCallback, 0)
		consoleHandlerCallback = 0
	}
}
