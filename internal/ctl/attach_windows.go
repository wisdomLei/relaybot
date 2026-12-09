//go:build windows

package ctl

import (
	"os"
	"syscall"
)

const (
	attachParentProcess = ^uintptr(0) // (DWORD)-1
	stdOutputHandle     = ^uintptr(11)
	stdErrorHandle      = ^uintptr(12)
)

var (
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
	procGetStdHandle  = kernel32.NewProc("GetStdHandle")
)

// attachConsole reconnects a GUI-subsystem process to the console that launched
// it. Release builds use -H windowsgui, so stdout/stderr are not wired up by
// default; without this, an interactive `relaybot ctl ...` would print nothing.
// Every failure is silent: redirection, pipes and non-console launches already
// work without a console, and this must never break automation.
func attachConsole() {
	if result, _, _ := procAttachConsole.Call(attachParentProcess); result == 0 {
		return
	}
	if handle, _, _ := procGetStdHandle.Call(stdOutputHandle); validHandle(handle) {
		os.Stdout = os.NewFile(handle, "stdout")
	}
	if handle, _, _ := procGetStdHandle.Call(stdErrorHandle); validHandle(handle) {
		os.Stderr = os.NewFile(handle, "stderr")
	}
}

func validHandle(handle uintptr) bool {
	return handle != 0 && handle != ^uintptr(0)
}
