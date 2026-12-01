//go:build !windows

package security

import "os"

func ProtectFile(path string) error {
	if path == "" {
		return os.ErrInvalid
	}
	return os.Chmod(path, 0o600)
}
