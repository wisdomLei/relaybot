//go:build windows

package desktop

import (
	"errors"
	"fmt"
	"os/exec"
	"sync"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL            = windows.NewLazySystemDLL("kernel32.dll")
	procSetConsoleCtrl     = kernel32DLL.NewProc("SetConsoleCtrlHandler")
	consoleHandlerMu       sync.Mutex
	consoleHandlerCallback uintptr
)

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

func killChildProcess(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		return err
	}
	return nil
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
