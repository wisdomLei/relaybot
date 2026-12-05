//go:build windows

package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

type instanceLock struct {
	handle windows.Handle
}

// acquireDesktopInstance creates or opens the per-user named mutex for root.
// The second boolean reports that another desktop shell already owns it.
func acquireDesktopInstance(root string) (*instanceLock, bool, error) {
	name, err := windows.UTF16PtrFromString(instanceName(root))
	if err != nil {
		return nil, false, err
	}
	handle, err := windows.CreateMutex(nil, false, name)
	if err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			_ = windows.CloseHandle(handle)
			return nil, true, nil
		}
		return nil, false, err
	}
	return &instanceLock{handle: handle}, false, nil
}

func (l *instanceLock) Release() {
	if l == nil || l.handle == 0 {
		return
	}
	_ = windows.CloseHandle(l.handle)
	l.handle = 0
}

func instanceName(root string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(root))))
	return `Local\RelayBotDesktop-` + hex.EncodeToString(sum[:8])
}
