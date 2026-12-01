package pluginhost

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// resolveExecutablePath joins a manifest executable name under the plugin
// directory. Builtin manifests are shared by every platform and keep the
// Windows spelling ("echo.exe"), while a Unix build produces a plain "echo"
// binary. On non-Windows platforms, fall back to the extension-less name when
// the literal file is missing. The helper still returns the original path if
// neither exists, so the caller's stat error names what was expected.
func resolveExecutablePath(dir, name string) (string, error) {
	path, err := safeJoin(dir, name)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	if runtime.GOOS != "windows" && strings.EqualFold(filepath.Ext(name), ".exe") {
		alternative, joinErr := safeJoin(dir, strings.TrimSuffix(name, filepath.Ext(name)))
		if joinErr == nil {
			if _, statErr := os.Stat(alternative); statErr == nil {
				return alternative, nil
			}
		}
	}
	return path, nil
}
