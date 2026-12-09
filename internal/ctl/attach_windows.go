//go:build windows

package ctl

import (
	"os"
	"syscall"
)

const (
	// attachParentProcess is (DWORD)-1: attach to the parent process's console.
	attachParentProcess = ^uintptr(0)
	// Kernel32 standard handle selectors, as DWORDs: STD_OUTPUT_HANDLE is -11
	// and STD_ERROR_HANDLE is -12. Off-by-one here silently binds stdout to
	// stderr (that shipped once in 1.2.4); attach_windows_test.go pins these
	// against syscall.STD_*.
	stdOutputHandle = ^uintptr(10)
	stdErrorHandle  = ^uintptr(11)
	// FILE_TYPE_UNKNOWN, with a zero last error, still means a usable handle.
	fileTypeUnknown = 0
)

var (
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
	procGetStdHandle  = kernel32.NewProc("GetStdHandle")
	procGetFileType   = kernel32.NewProc("GetFileType")
)

// attachConsole reconnects a GUI-subsystem process to the console that launched
// it. Release builds use -H windowsgui, so stdout/stderr are not wired up by
// default; without this, an interactive `relaybot ctl ...` would print nothing.
// Every failure is silent: redirection, pipes and non-console launches already
// work without a console, and this must never break automation.
//
// Only a stream without a usable inherited handle is rebound. A redirected file
// or pipe keeps its original os.File, so `ctl ... > out.json 2> err.txt` writes
// where the caller asked even though the launcher has a console.
func attachConsole() {
	outUsable := stdHandleUsable(stdOutputHandle)
	errUsable := stdHandleUsable(stdErrorHandle)
	if outUsable && errUsable {
		return
	}
	if result, _, _ := procAttachConsole.Call(attachParentProcess); result == 0 {
		return
	}
	// Re-read the handle after attaching: the console supplies it. The original
	// redirected handle, if any, stays open in the os.File we do not touch.
	if !outUsable {
		if handle, _, _ := procGetStdHandle.Call(stdOutputHandle); validHandle(handle) {
			os.Stdout = os.NewFile(handle, "stdout")
		}
	}
	if !errUsable {
		if handle, _, _ := procGetStdHandle.Call(stdErrorHandle); validHandle(handle) {
			os.Stderr = os.NewFile(handle, "stderr")
		}
	}
}

// stdHandleUsable reports whether the process already has a working handle for
// the given selector: a file, a pipe, or a console handle inherited from the
// launcher. Such a handle must never be replaced.
func stdHandleUsable(which uintptr) bool {
	handle, _, _ := procGetStdHandle.Call(which)
	if !validHandle(handle) {
		return false
	}
	kind, _, err := procGetFileType.Call(handle)
	if kind != fileTypeUnknown {
		return true
	}
	// GetFileType returns FILE_TYPE_UNKNOWN for an invalid handle and sets the
	// last error; without an error it is still an exotic but usable device.
	errno, _ := err.(syscall.Errno)
	return errno == 0
}

func validHandle(handle uintptr) bool {
	return handle != 0 && handle != ^uintptr(0)
}
