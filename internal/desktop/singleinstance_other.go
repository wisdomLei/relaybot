//go:build !windows

package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

type instanceLock struct {
	path string
}

// acquireDesktopInstance uses an exclusive lock file on non-Windows platforms
// so the package stays buildable and testable.
func acquireDesktopInstance(root string) (*instanceLock, bool, error) {
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(root))))
	path := filepath.Join(os.TempDir(), "relaybot-desktop-"+hex.EncodeToString(sum[:8])+".lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	_ = file.Close()
	return &instanceLock{path: path}, false, nil
}

func (l *instanceLock) Release() {
	if l != nil && l.path != "" {
		_ = os.Remove(l.path)
	}
}
