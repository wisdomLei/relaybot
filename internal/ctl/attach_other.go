//go:build !windows

package ctl

// attachConsole is a no-op outside Windows: a non-GUI binary inherits the
// terminal's standard handles already.
func attachConsole() {}
