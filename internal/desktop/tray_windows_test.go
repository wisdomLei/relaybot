//go:build windows

package desktop

import (
	"testing"
	"time"
)

// TestTrayStartStopSmoke exercises the native tray window and icon. On
// sessions without an Explorer notification area (services, CI) the icon
// cannot be added; the test skips instead of failing.
func TestTrayStartStopSmoke(t *testing.T) {
	tray, err := newPlatformTray()
	if err != nil {
		t.Skipf("tray unavailable: %v", err)
	}
	if err := tray.Start(TrayActions{}); err != nil {
		t.Skipf("notification area unavailable: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if err := tray.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
}
