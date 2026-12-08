//go:build windows

package main

import "github.com/wisdomLei/relaybot/internal/desktop"

// runDefault is the Windows release entry: a tray shell that supervises the
// host and runner as child processes of this same executable.
func runDefault(string) error {
	return desktop.Run(desktop.Spec{})
}
