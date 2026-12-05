//go:build !windows

package main

// runDefault runs the host in the foreground on Linux/macOS. A service manager
// or terminal owns the process; the release's Linux shell is a systemd unit
// that invokes --mode=host explicitly, so this path stays predictable.
func runDefault(configPath string) error {
	return runHost(configPath)
}
