package scriptplugin

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func TestScriptErrorCodeMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want ScriptErrorCode
	}{
		{"permission sentinel", fmt.Errorf("%w: not granted", channel.ErrPermission), ScriptPermissionDenied},
		{"invalid sentinel", fmt.Errorf("%w: bad args", channel.ErrInvalid), ScriptInvalidArgs},
		{"rate limited", channel.ErrRateLimited, ScriptQuotaExceeded},
		{"invocation timeout", fmt.Errorf("%w: exceeded 10s", ErrTimeout), ScriptTimeout},
		{"context deadline", context.DeadlineExceeded, ScriptTimeout},
		{"explicit quota", withCode(ScriptQuotaExceeded, errors.New("too big")), ScriptQuotaExceeded},
		{"explicit network", withCode(ScriptNetworkBlocked, errors.New("blocked")), ScriptNetworkBlocked},
		{"explicit wins over sentinel", withCode(ScriptInternal, channel.ErrPermission), ScriptInternal},
		{"unknown error", errors.New("boom"), ScriptInternal},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := scriptErrorCode(testCase.err); got != testCase.want {
				t.Fatalf("scriptErrorCode(%v) = %q, want %q", testCase.err, got, testCase.want)
			}
		})
	}
}

func TestCodedErrorKeepsMessageAndSentinel(t *testing.T) {
	err := withCode(ScriptQuotaExceeded, fmt.Errorf("%w: quota exceeded", channel.ErrRateLimited))
	if err.Error() != "channel rate limited: quota exceeded" {
		t.Fatalf("message = %q", err.Error())
	}
	if !errors.Is(err, channel.ErrRateLimited) {
		t.Fatal("codedError lost the sentinel")
	}
}
