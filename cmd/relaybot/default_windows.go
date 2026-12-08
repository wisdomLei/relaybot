//go:build windows

package main

import "github.com/wisdomLei/relaybot/internal/desktop"

// runDefault is the Windows release entry: a tray shell that supervises the
// host and runner as child processes of this same executable. The shell reads
// the same relaybot.json a --mode=host launch would, and the host child gets
// the --config flag so both processes stay on one configuration source.
func runDefault(configPath string) error {
	return desktop.Run(desktop.Spec{
		ConfigPath: configPath,
		HostArgs:   hostArgsForDefault(configPath),
	})
}
