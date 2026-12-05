package adapterpkg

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

func adapterManifest(id, version, kind string) map[string]any {
	return map[string]any{
		"protocol": "relaybot.ext/v1",
		"kind":     kind,
		"id":       id,
		"version":  version,
		"channels": []map[string]any{{"id": id + ":default", "name": "Demo"}},
		"capabilities": map[string]any{
			"send": map[string]any{}, "receive": map[string]any{},
			"session": map[string]any{}, "manage": map[string]any{},
		},
	}
}

func adapterJSON(id, version, entry, platformOS, platformArch, manifestKind string) string {
	raw, _ := json.Marshal(adapterManifest(id, version, manifestKind))
	document := map[string]any{
		"protocol": PackageProtocol, "type": PackageType,
		"id": id, "version": version, "displayName": "Demo Adapter",
		"entry": entry, "args": []string{"--demo"}, "autostart": true,
		"platform": map[string]string{"os": platformOS, "arch": platformArch},
		"manifest": json.RawMessage(raw),
		"private":  []string{"private/core.exe"},
	}
	encoded, _ := json.Marshal(document)
	return string(encoded)
}

func writeAdapterPackage(t *testing.T, dir string, files map[string]string) string {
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

func validFiles(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"adapter.json":         adapterJSON("demo", "1.2.0", "bin/demo-adapter.exe", runtime.GOOS, runtime.GOARCH, "adapter"),
		"bin/demo-adapter.exe": "binary",
		"private/core.exe":     "core",
		"assets/a.txt":         "hello",
	}
}

func TestPreviewAndInstallAdapterPackage(t *testing.T) {
	dir := t.TempDir()
	zipPath := writeAdapterPackage(t, dir, validFiles(t))
	preview, err := PreviewPackage(zipPath)
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	if preview.ID != "demo" || preview.Version != "1.2.0" ||
		preview.DisplayName != "Demo Adapter" || preview.Entry != "bin/demo-adapter.exe" {
		t.Fatalf("preview = %+v", preview)
	}
	if preview.Platform.OS != runtime.GOOS || preview.Platform.Arch != runtime.GOARCH {
		t.Fatalf("platform = %+v", preview.Platform)
	}
	if preview.Protocol != PackageProtocol || preview.ManifestProtocol != "relaybot.ext/v1" ||
		len(preview.Channels) != 1 ||
		preview.Channels[0].ID != "demo:default" {
		t.Fatalf("manifest preview = %+v", preview)
	}
	if len(preview.PrivateDependencies) != 1 || preview.PrivateDependencies[0] != "private/core.exe" {
		t.Fatalf("private = %+v", preview.PrivateDependencies)
	}
	if preview.PackageHash == "" || preview.PackageSize == 0 {
		t.Fatalf("hashes = %+v", preview)
	}

	root := filepath.Join(dir, "packages")
	pkg, err := Install(zipPath, root)
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if pkg.Dir != filepath.Join(root, "demo", "1.2.0") {
		t.Fatalf("package dir = %q", pkg.Dir)
	}
	if !strings.HasPrefix(pkg.Entry, pkg.Dir) || pkg.ExecutableHash == "" || pkg.PackageHash == "" {
		t.Fatalf("package = %+v", pkg)
	}
	if err := VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if err := os.WriteFile(pkg.Entry, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err == nil {
		t.Fatal("tampered executable passed verification")
	}
}

func TestInstallMakesEntryAndPrivateBinariesExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose Unix executable bits")
	}
	dir := t.TempDir()
	zipPath := writeAdapterPackage(t, dir, validFiles(t))
	pkg, err := Install(zipPath, filepath.Join(dir, "packages"))
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	for _, path := range []string{pkg.Entry, filepath.Join(pkg.Dir, "private", "core.exe")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&0o111 == 0 {
			t.Fatalf("%s is not executable: %v", path, info.Mode())
		}
	}
	info, err := os.Stat(filepath.Join(pkg.Dir, "assets", "a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 != 0 {
		t.Fatalf("resource file became executable: %v", info.Mode())
	}
}

func TestPreviewRejectsPlatformMismatch(t *testing.T) {
	dir := t.TempDir()
	osName, arch := "linux", "amd64"
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		osName, arch = "windows", "amd64"
	}
	files := validFiles(t)
	files["adapter.json"] = adapterJSON("demo", "1.2.0", "bin/demo-adapter.exe", osName, arch, "adapter")
	zipPath := writeAdapterPackage(t, dir, files)
	_, err := PreviewPackage(zipPath)
	if err == nil {
		t.Fatal("mismatched platform was accepted")
	}
	if !strings.Contains(err.Error(), runtime.GOOS) || !strings.Contains(err.Error(), osName) {
		t.Fatalf("platform error = %v", err)
	}
	if _, err := Install(zipPath, filepath.Join(dir, "packages")); err == nil {
		t.Fatal("mismatched platform installed")
	}
}

func TestPreviewRejectsWrongManifestKindAndIdentity(t *testing.T) {
	dir := t.TempDir()
	for name, document := range map[string]string{
		"kind": adapterJSON("demo", "1.2.0", "bin/demo-adapter.exe", runtime.GOOS, runtime.GOARCH, "plugin"),
		"id":   adapterJSON("demo", "1.2.0", "bin/demo-adapter.exe", runtime.GOOS, runtime.GOARCH, "adapter"),
	} {
		files := validFiles(t)
		files["adapter.json"] = document
		if name == "id" {
			var parsed map[string]any
			_ = json.Unmarshal([]byte(document), &parsed)
			manifest := adapterManifest("other", "1.2.0", "adapter")
			raw, _ := json.Marshal(manifest)
			parsed["manifest"] = json.RawMessage(raw)
			encoded, _ := json.Marshal(parsed)
			files["adapter.json"] = string(encoded)
		}
		zipPath := writeAdapterPackage(t, dir, files)
		if _, err := PreviewPackage(zipPath); err == nil {
			t.Fatalf("%s package was accepted", name)
		}
	}
}

func TestPreviewRejectsUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	for name, mutate := range map[string]func(map[string]string){
		"absolute entry": func(files map[string]string) {
			files["adapter.json"] = adapterJSON("demo", "1.2.0", `C:\demo.exe`, runtime.GOOS, runtime.GOARCH, "adapter")
		},
		"traversal entry": func(files map[string]string) {
			files["adapter.json"] = adapterJSON("demo", "1.2.0", "../demo.exe", runtime.GOOS, runtime.GOARCH, "adapter")
		},
		"private traversal": func(files map[string]string) {
			var parsed map[string]any
			_ = json.Unmarshal([]byte(files["adapter.json"]), &parsed)
			parsed["private"] = []string{"../core.exe"}
			encoded, _ := json.Marshal(parsed)
			files["adapter.json"] = string(encoded)
		},
		"missing private": func(files map[string]string) {
			delete(files, "private/core.exe")
		},
		"missing entry": func(files map[string]string) {
			delete(files, "bin/demo-adapter.exe")
		},
	} {
		t.Run(name, func(t *testing.T) {
			files := validFiles(t)
			mutate(files)
			zipPath := writeAdapterPackage(t, dir, files)
			if _, err := PreviewPackage(zipPath); err == nil {
				t.Fatal("unsafe package was accepted")
			}
		})
	}
}

func TestPreviewRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "symlink.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	manifest, err := writer.Create("adapter.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = manifest.Write([]byte(adapterJSON("demo", "1.2.0", "bin/demo-adapter.exe", runtime.GOOS, runtime.GOARCH, "adapter")))
	header := &zip.FileHeader{Name: "bin/demo-adapter.exe", Method: zip.Deflate}
	header.SetMode(os.ModeSymlink | 0o777)
	link, err := writer.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = link.Write([]byte("../../other"))
	privateHeader := &zip.FileHeader{Name: "private/core.exe", Method: zip.Deflate}
	privateEntry, err := writer.CreateHeader(privateHeader)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = privateEntry.Write([]byte("core"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
	if _, err := PreviewPackage(path); err == nil {
		t.Fatal("symlink package was accepted")
	}
}

func TestExtractFileWritesDeclaredByteCount(t *testing.T) {
	dir := t.TempDir()
	path := writeAdapterPackage(t, dir, validFiles(t))
	reader, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	for _, file := range reader.File {
		if file.Name != "bin/demo-adapter.exe" {
			continue
		}
		target := filepath.Join(dir, "entry.bin")
		written, err := extractFile(file, target)
		if err != nil {
			t.Fatalf("extract: %v", err)
		}
		if uint64(written) != file.UncompressedSize64 {
			t.Fatalf("written = %d, declared = %d", written, file.UncompressedSize64)
		}
		data, err := os.ReadFile(target)
		if err != nil || string(data) != "binary" {
			t.Fatalf("content = %q, err %v", data, err)
		}
		return
	}
	t.Fatal("entry not found in test package")
}

func TestInstallRejectsDeclaredSizeMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mismatch.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	manifest, err := writer.Create("adapter.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = manifest.Write([]byte(adapterJSON("demo", "1.2.0", "bin/demo-adapter.exe", runtime.GOOS, runtime.GOARCH, "adapter")))
	privateEntry, err := writer.Create("private/core.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = privateEntry.Write([]byte("core"))

	payload := []byte("this is longer than the declared one byte")
	header := &zip.FileHeader{Name: "bin/demo-adapter.exe", Method: zip.Store}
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

	// Preview only inspects the archive directory; installation reads bytes and
	// must reject the mismatch instead of writing a truncated file.
	if _, err := Install(path, filepath.Join(dir, "packages")); err == nil {
		t.Fatal("declared-size mismatch was accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "demo", "1.2.0")); !os.IsNotExist(err) {
		t.Fatalf("partial package was left behind: %v", err)
	}
}

func TestPackageSizeLimits(t *testing.T) {
	if !packageTooLarge(MaxPackageBytes+1) || packageTooLarge(MaxPackageBytes) {
		t.Fatal("package size limit check is wrong")
	}
	if !entryTooLarge(MaxFileBytes+1) || entryTooLarge(MaxFileBytes) {
		t.Fatal("entry size limit check is wrong")
	}
	if !totalTooLarge(MaxTotalBytes+1) || totalTooLarge(MaxTotalBytes) {
		t.Fatal("total size limit check is wrong")
	}
}
