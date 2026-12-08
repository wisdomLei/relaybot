package app

import (
	"archive/zip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/pluginruntime"
	"github.com/wisdomLei/relaybot/internal/store"
)

func writeScriptPreviewPackage(t *testing.T, dir string) string {
	t.Helper()
	manifest, _ := json.Marshal(map[string]any{
		"protocol": "relaybot.ext/v1", "kind": "plugin",
		"id": "scripted", "version": "2.0.0",
	})
	document, _ := json.Marshal(map[string]any{
		"id": "scripted", "version": "2.0.0", "displayName": "Scripted",
		"entry": "plugin.js", "runtime": "script", "engine": "js",
		"limits":      map[string]any{"timeoutMs": 2500, "maxResponseBytes": 4096},
		"permissions": map[string]any{"network": []string{"api.example.com"}, "storage": true},
		"manifest":    json.RawMessage(manifest),
	})
	path := filepath.Join(dir, "scripted.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range map[string]string{
		"plugin.json": string(document), "plugin.js": "relaybot.onMessage(() => {})",
	} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = entry.Write([]byte(content))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPreviewMappingReportsScriptRuntime(t *testing.T) {
	path := writeScriptPreviewPackage(t, t.TempDir())
	control := pluginControl{runtime: &pluginruntime.Runtime{}}
	preview, err := control.PreviewPackage(path)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Runtime != pluginpkg.RuntimeScript || preview.Engine != pluginpkg.EngineJS {
		t.Fatalf("runtime = %q/%q", preview.Runtime, preview.Engine)
	}
	if preview.Limits == nil || preview.Limits.TimeoutMs != 2500 ||
		preview.Limits.MaxResponseBytes != 4096 {
		t.Fatalf("limits = %+v", preview.Limits)
	}
	if preview.RuntimePermissions == nil || !preview.RuntimePermissions.Storage ||
		len(preview.RuntimePermissions.Network) != 1 {
		t.Fatalf("runtime permissions = %+v", preview.RuntimePermissions)
	}
}

func TestInstallViewReportsScriptRuntime(t *testing.T) {
	view := installView(store.PluginInstallation{
		PluginID: "scripted", Runtime: pluginpkg.RuntimeScript, Engine: pluginpkg.EngineJS,
	})
	if view.Runtime != pluginpkg.RuntimeScript || view.Engine != pluginpkg.EngineJS {
		t.Fatalf("runtime = %q/%q", view.Runtime, view.Engine)
	}
	process := installView(store.PluginInstallation{PluginID: "native"})
	if process.Runtime != "" || process.Engine != "" {
		t.Fatalf("process runtime = %q/%q", process.Runtime, process.Engine)
	}
}
