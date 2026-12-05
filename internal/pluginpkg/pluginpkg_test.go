package pluginpkg

import (
	"archive/zip"
	"encoding/json"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInstallExtractsPackageAndHashesEntry(t *testing.T) {
	dir := t.TempDir()
	zipPath := writePackage(t, dir, map[string]string{
		"plugin.json":    pluginJSON("demo", "1.0.0", "bin/plugin.exe", "demo"),
		"bin/plugin.exe": "binary",
		"assets/a.txt":   "hello",
	})
	pkg, err := Install(zipPath, filepath.Join(dir, "packages"))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if pkg.ID != "demo" || pkg.Version != "1.0.0" {
		t.Fatalf("package = %+v", pkg)
	}
	if pkg.PackageHash == "" || pkg.ExecutableHash == "" {
		t.Fatal("hashes are empty")
	}
	data, err := os.ReadFile(filepath.Join(pkg.Dir, "assets", "a.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("asset = %q, err %v", data, err)
	}
	if err := VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// A modified executable must fail the pre-start check.
	if err := os.WriteFile(pkg.Entry, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err == nil {
		t.Fatal("tampered executable passed verification")
	}
}

func TestInstallMakesEntryExecutableOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose Unix executable bits")
	}
	dir := t.TempDir()
	zipPath := writePackage(t, dir, map[string]string{
		"plugin.json": pluginJSON("demo", "1.0.0", "bin/plugin", "demo"),
		"bin/plugin":  "binary",
	})
	pkg, err := Install(zipPath, filepath.Join(dir, "packages"))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	info, err := os.Stat(pkg.Entry)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("entry is not executable: %v", info.Mode())
	}
}

func TestInstallRejectsDeclaredSizeMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mismatch.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	document, err := writer.Create("plugin.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = document.Write([]byte(pluginJSON("demo", "1.0.0", "bin/plugin.exe", "demo")))

	payload := []byte("this is longer than the declared one byte")
	header := &zip.FileHeader{Name: "bin/plugin.exe", Method: zip.Store}
	header.CompressedSize64 = uint64(len(payload))
	header.UncompressedSize64 = 1
	header.CRC32 = crc32.ChecksumIEEE(payload)
	raw, err := writer.CreateRaw(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()

	if _, err := Install(path, filepath.Join(dir, "packages")); err == nil {
		t.Fatal("declared-size mismatch was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "demo", "1.0.0")); !os.IsNotExist(err) {
		t.Fatalf("partial package was left behind: %v", err)
	}
}

func TestInstallRejectsTraversalAndMissingEntry(t *testing.T) {
	dir := t.TempDir()
	for name, files := range map[string]map[string]string{
		"traversal": {
			"plugin.json":    pluginJSON("demo", "1.0.0", "bin/plugin.exe", "demo"),
			"../evil.txt":    "x",
			"bin/plugin.exe": "x",
		},
		"missing": {
			"plugin.json": pluginJSON("demo", "1.0.0", "bin/plugin.exe", "demo"),
			"other.txt":   "x",
		},
		"mismatch": {
			"plugin.json":    pluginJSON("demo", "1.0.0", "bin/plugin.exe", "other"),
			"bin/plugin.exe": "x",
		},
	} {
		t.Run(name, func(t *testing.T) {
			zipPath := writePackage(t, dir, files)
			if _, err := Install(zipPath, filepath.Join(dir, "packages-"+name)); err == nil {
				t.Fatal("package was accepted")
			}
		})
	}
}

func pluginJSON(id, version, entry, manifestID string) string {
	manifest := map[string]any{
		"protocol": "relaybot.ext/v1",
		"kind":     "plugin",
		"id":       manifestID,
		"version":  version,
	}
	raw, _ := json.Marshal(manifest)
	document := map[string]any{
		"id": id, "version": version, "displayName": id,
		"entry": entry, "manifest": json.RawMessage(raw),
	}
	encoded, _ := json.Marshal(document)
	return string(encoded)
}

func writePackage(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "-")+".zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, content := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPackageVersionMustBeSemver(t *testing.T) {
	for _, version := range []string{"1.0.0", "0.0.1", "10.20.30", "1.2.3-rc.1", "1.2.3+build.5"} {
		t.Run("accept "+version, func(t *testing.T) {
			dir := t.TempDir()
			zipPath := writePackage(t, dir, map[string]string{
				"plugin.json":    pluginJSON("demo", version, "bin/plugin.exe", "demo"),
				"bin/plugin.exe": "binary",
			})
			if _, err := Install(zipPath, filepath.Join(dir, "packages")); err != nil {
				t.Fatalf("version %q was rejected: %v", version, err)
			}
		})
	}
	for _, version := range []string{"1.0", "v1.0.0", "1.0.0.0", "01.0.0", "1.0.0-", "1.0.0-rc..1", "1.0.0+"} {
		t.Run("reject "+version, func(t *testing.T) {
			dir := t.TempDir()
			zipPath := writePackage(t, dir, map[string]string{
				"plugin.json":    pluginJSON("demo", version, "bin/plugin.exe", "demo"),
				"bin/plugin.exe": "binary",
			})
			_, err := Install(zipPath, filepath.Join(dir, "packages"))
			if err == nil || !strings.Contains(err.Error(), "not semver") {
				t.Fatalf("version %q error = %v, want a semver rejection", version, err)
			}
		})
	}
}

func TestProcessPackageDefaultsToBackwardCompatibleRuntime(t *testing.T) {
	dir := t.TempDir()
	zipPath := writePackage(t, dir, map[string]string{
		"plugin.json":    pluginJSON("demo", "1.0.0", "bin/plugin.exe", "demo"),
		"bin/plugin.exe": "binary",
	})
	preview, err := PreviewPackage(zipPath)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Runtime != RuntimeProcess {
		t.Fatalf("runtime = %q, want process", preview.Runtime)
	}
	if preview.Engine != "" || preview.Limits != (Limits{}) {
		t.Fatalf("process package has script metadata: %+v", preview)
	}
	if len(preview.RuntimePermissions.Network) != 0 || preview.RuntimePermissions.Storage {
		t.Fatalf("process package has sandbox permissions: %+v", preview.RuntimePermissions)
	}
}

func TestScriptTimeoutLimitIsEnforcedAtInstall(t *testing.T) {
	dir := t.TempDir()
	over := writeScriptPackage(t, dir, map[string]any{
		"runtime": "script", "engine": "js",
		"limits": map[string]any{"timeoutMs": MaxScriptTimeoutMs + 1},
	})
	if _, err := PreviewPackage(over); err == nil ||
		!strings.Contains(err.Error(), "exceeds the maximum") {
		t.Fatalf("over-budget timeout error = %v", err)
	}

	exact := writeScriptPackage(t, dir, map[string]any{
		"runtime": "script", "engine": "js",
		"limits": map[string]any{"timeoutMs": MaxScriptTimeoutMs},
	})
	preview, err := PreviewPackage(exact)
	if err != nil {
		t.Fatalf("preview at the limit: %v", err)
	}
	if preview.Limits.TimeoutMs != MaxScriptTimeoutMs {
		t.Fatalf("timeout = %d", preview.Limits.TimeoutMs)
	}
}

func TestScriptPackagePreviewAndInstall(t *testing.T) {
	dir := t.TempDir()
	zipPath := writeScriptPackage(t, dir, map[string]any{
		"runtime": "script", "engine": "js",
		"limits":      map[string]any{"timeoutMs": 2500, "memoryMb": 32, "maxResponseBytes": 4096},
		"permissions": map[string]any{"network": []string{"api.example.com", "127.0.0.1:8080"}, "storage": true},
	})
	preview, err := PreviewPackage(zipPath)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.Runtime != RuntimeScript || preview.Engine != EngineJS {
		t.Fatalf("runtime metadata = %+v", preview)
	}
	if preview.Limits.TimeoutMs != 2500 || preview.Limits.MemoryMb != 32 ||
		preview.Limits.MaxResponseBytes != 4096 {
		t.Fatalf("limits = %+v", preview.Limits)
	}
	if !preview.RuntimePermissions.Storage ||
		len(preview.RuntimePermissions.Network) != 2 {
		t.Fatalf("permissions = %+v", preview.RuntimePermissions)
	}
	pkg, err := Install(zipPath, filepath.Join(dir, "packages"))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if pkg.Runtime != RuntimeScript || pkg.Engine != EngineJS ||
		pkg.Limits.TimeoutMs != 2500 || !pkg.Permissions.Storage {
		t.Fatalf("installed package metadata = %+v", pkg)
	}
	if err := VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err != nil {
		t.Fatalf("script entry hash: %v", err)
	}
}

func TestScriptPackageValidation(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]map[string]any{
		"script without engine": {"runtime": "script"},
		"unknown engine":        {"runtime": "script", "engine": "wasm"},
		"process with engine":   {"runtime": "process", "engine": "js"},
		"unknown runtime":       {"runtime": "native"},
		"negative timeout":      {"runtime": "script", "engine": "js", "limits": map[string]any{"timeoutMs": -1}},
		"scoped network host":   {"runtime": "script", "engine": "js", "permissions": map[string]any{"network": []string{"https://example.com"}}},
		"bad port":              {"runtime": "script", "engine": "js", "permissions": map[string]any{"network": []string{"example.com:99999"}}},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			zipPath := writeScriptPackage(t, dir, extra)
			if _, err := PreviewPackage(zipPath); err == nil {
				t.Fatal("package was accepted")
			}
		})
	}
}

func writeScriptPackage(t *testing.T, dir string, extra map[string]any) string {
	t.Helper()
	manifest := map[string]any{
		"protocol": "relaybot.ext/v1", "kind": "plugin",
		"id": "scripted", "version": "0.1.0",
	}
	rawManifest, _ := json.Marshal(manifest)
	document := map[string]any{
		"id": "scripted", "version": "0.1.0", "displayName": "Scripted",
		"entry": "plugin.js", "manifest": json.RawMessage(rawManifest),
	}
	for key, value := range extra {
		document[key] = value
	}
	encoded, _ := json.Marshal(document)
	return writePackage(t, dir, map[string]string{
		"plugin.json": string(encoded),
		"plugin.js":   "relaybot.onMessage(ctx => ctx.reply('hi'))",
	})
}
