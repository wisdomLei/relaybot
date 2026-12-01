//go:build !windows && !linux && !darwin

package process

import (
	"errors"
	"os/exec"
)

// This file is only compiled on platforms RelayBot does not support yet. It
// keeps the package buildable so a cross-compile fails with a clear runtime
// error instead of a missing-symbol compile error.

type Job struct{}

func NewJob(uint64) (*Job, error) { return &Job{}, nil }
func (*Job) Assign(int) error     { return nil }
func (*Job) Close() error         { return nil }

type Identity struct {
	PID          uint32
	CreationTime uint64
	Executable   string
}

func Identify(int) (Identity, error)     { return Identity{}, errors.New("unsupported platform") }
func (Identity) Matches(Identity) bool   { return false }
func IsAlive(int) bool                   { return false }
func KillExact(Identity) error           { return errors.New("unsupported platform") }
func ConfigureHidden(*exec.Cmd)          {}
func ConfigureSuspendedHidden(*exec.Cmd) {}
func ResumeThreads(int) error            { return errors.New("unsupported platform") }
func ConstantTimeEqualPaths(left, right string) bool { return left == right }
