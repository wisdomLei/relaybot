//go:build !windows

package desktop

import "errors"

func newPlatformTray() (Tray, error) {
	return nil, errors.New("system tray is only implemented on Windows")
}
