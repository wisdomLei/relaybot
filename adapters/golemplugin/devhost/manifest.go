package devhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"relaybot/internal/domain"
)

// Manifest is a validated plugin directory and manifest.
type Manifest struct {
	Dir        string
	Path       string
	Executable string
	domain.PluginManifest
}

// LoadManifest reads plugin.json and resolves its executable inside Dir.
func LoadManifest(dir, manifestPath string) (Manifest, error) {
	if strings.TrimSpace(dir) == "" {
		return Manifest{}, errors.New("plugin directory is empty")
	}
	absoluteDir, err := filepath.Abs(dir)
	if err != nil {
		return Manifest{}, fmt.Errorf("resolve plugin directory: %w", err)
	}
	absoluteDir = filepath.Clean(absoluteDir)
	if strings.TrimSpace(manifestPath) == "" {
		manifestPath = filepath.Join(absoluteDir, "plugin.json")
	} else if absolute, err := filepath.Abs(manifestPath); err == nil {
		manifestPath = absolute
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return Manifest{}, fmt.Errorf("read plugin manifest: %w", err)
	}
	var value domain.PluginManifest
	if err := json.Unmarshal(raw, &value); err != nil {
		return Manifest{}, fmt.Errorf("decode plugin manifest: %w", err)
	}
	if strings.TrimSpace(value.ID) == "" {
		return Manifest{}, errors.New("plugin manifest id is empty")
	}
	executable, err := safeJoin(absoluteDir, value.Executable)
	if err != nil {
		return Manifest{}, err
	}
	// Manifests are shared across platforms. A Unix build of an example plugin
	// is named "echo" while plugin.json still says "echo.exe", so try the
	// extension-less spelling before rejecting the directory.
	if _, statErr := os.Stat(executable); statErr != nil && runtime.GOOS != "windows" {
		if extension := filepath.Ext(value.Executable); strings.EqualFold(extension, ".exe") {
			if alternative, joinErr := safeJoin(absoluteDir, strings.TrimSuffix(value.Executable, extension)); joinErr == nil {
				if _, alternativeErr := os.Stat(alternative); alternativeErr == nil {
					executable = alternative
				}
			}
		}
	}
	info, err := os.Stat(executable)
	if err != nil {
		return Manifest{}, fmt.Errorf("plugin executable: %w", err)
	}
	if info.IsDir() {
		return Manifest{}, errors.New("plugin executable is a directory")
	}
	return Manifest{
		Dir: absoluteDir, Path: manifestPath,
		Executable: executable, PluginManifest: value,
	}, nil
}

func safeJoin(root, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("plugin executable is empty")
	}
	joined := filepath.Join(root, filepath.FromSlash(name))
	relative, err := filepath.Rel(root, joined)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("plugin executable escapes the plugin directory")
	}
	return filepath.Clean(joined), nil
}
