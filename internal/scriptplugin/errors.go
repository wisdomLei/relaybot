package scriptplugin

import (
	"context"
	"errors"
	"fmt"

	"github.com/dop251/goja"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// ScriptErrorCode is the stable set of codes exposed to scripts as err.code.
// The set is part of the v1 plugin contract (docs/plugin-contract.md); names
// and values must not change, and new categories need a contract change.
type ScriptErrorCode string

const (
	ScriptPermissionDenied ScriptErrorCode = "permission_denied"
	ScriptQuotaExceeded    ScriptErrorCode = "quota_exceeded"
	ScriptTimeout          ScriptErrorCode = "timeout"
	ScriptNetworkBlocked   ScriptErrorCode = "network_blocked"
	ScriptInvalidArgs      ScriptErrorCode = "invalid_args"
	ScriptInternal         ScriptErrorCode = "internal"
)

// codedError attaches a script-facing code to an error without changing its
// message or breaking errors.Is.
type codedError struct {
	code ScriptErrorCode
	err  error
}

func (e *codedError) Error() string { return e.err.Error() }
func (e *codedError) Unwrap() error { return e.err }

func withCode(code ScriptErrorCode, err error) error {
	if err == nil {
		return nil
	}
	return &codedError{code: code, err: err}
}

// invalidArgs marks a caller mistake: a missing or malformed argument to a ctx
// method. Scripts branch on this instead of matching message text.
func invalidArgs(format string, args ...any) error {
	return withCode(ScriptInvalidArgs, fmt.Errorf(format, args...))
}

// scriptErrorCode maps an error to the code a script sees. An explicit wrapper
// wins; host sentinels keep their meaning; anything else is internal because
// the script cannot act on it.
func scriptErrorCode(err error) ScriptErrorCode {
	var coded *codedError
	if errors.As(err, &coded) {
		return coded.code
	}
	switch {
	case errors.Is(err, channel.ErrPermission):
		return ScriptPermissionDenied
	case errors.Is(err, channel.ErrInvalid):
		return ScriptInvalidArgs
	case errors.Is(err, channel.ErrRateLimited):
		return ScriptQuotaExceeded
	case errors.Is(err, ErrTimeout), errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, context.Canceled):
		return ScriptTimeout
	default:
		return ScriptInternal
	}
}

// newScriptError builds the JS error thrown from a host-backed ctx method: the
// usual GoError object (name "GoError", message from the Go error) with the
// stable code property scripts branch on.
func newScriptError(vm *goja.Runtime, err error) *goja.Object {
	object := vm.NewGoError(err)
	_ = object.Set("code", string(scriptErrorCode(err)))
	return object
}
