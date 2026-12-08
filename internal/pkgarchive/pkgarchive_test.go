package pkgarchive

import (
	"archive/zip"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/internal/hostlimits"
)

// labels are the two callers. Every shared path is exercised once per label so
// the label-shaped error wording stays byte-for-byte what each installer had.
var labels = []string{"adapter", "plugin"}

func writeZip(t *testing.T, dir, name string, files map[string]string) string {
	t.Helper()
	path := filepath.Join(dir, name+".zip")
	stream, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(stream)
	for entryName, content := range files {
		entry, err := writer.Create(entryName)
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
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeRawZip lets a test forge a central-directory size for one entry without
// actually writing that many bytes.
func writeRawZip(t *testing.T, dir, name string, header *zip.FileHeader, payload []byte) string {
	t.Helper()
	path := filepath.Join(dir, name+".zip")
	stream, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(stream)
	document, err := writer.Create("pkg.json")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = document.Write([]byte(`{}`))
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
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func normalFiles() map[string]string {
	return map[string]string{
		"pkg.json":     `{"id":"demo"}`,
		"bin/entry":    "binary",
		"private/core": "core",
		"assets/a.txt": "hello",
	}
}

func privateFor(label string) []string {
	if label == "adapter" {
		return []string{"private/core"}
	}
	return nil
}

func TestExtractNormal(t *testing.T) {
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			zipPath := writeZip(t, dir, "normal", normalFiles())
			root := filepath.Join(dir, "packages")
			got, err := Extract(zipPath, root, "demo", "1.2.0", ExtractOptions{
				Label:   label,
				Entry:   "bin/entry",
				Private: privateFor(label),
			})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			wantDir := PackageDir(root, "demo", "1.2.0")
			if got.Dir != wantDir {
				t.Fatalf("dir = %q, want %q", got.Dir, wantDir)
			}
			wantEntry := filepath.Join(wantDir, "bin", "entry")
			if got.EntryPath != wantEntry {
				t.Fatalf("entry path = %q, want %q", got.EntryPath, wantEntry)
			}
			wantPackageHash, err := HashFile(zipPath)
			if err != nil {
				t.Fatal(err)
			}
			if got.PackageHash != wantPackageHash {
				t.Fatalf("package hash = %q, want %q", got.PackageHash, wantPackageHash)
			}
			wantExecutableHash, err := HashFile(got.EntryPath)
			if err != nil {
				t.Fatal(err)
			}
			if got.ExecutableHash != wantExecutableHash {
				t.Fatalf("executable hash = %q, want %q", got.ExecutableHash, wantExecutableHash)
			}
			for path, want := range map[string]string{
				got.EntryPath:                          "binary",
				filepath.Join(wantDir, "assets/a.txt"): "hello",
				filepath.Join(wantDir, "private/core"): "core",
				filepath.Join(wantDir, "pkg.json"):     `{"id":"demo"}`,
			} {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read %s: %v", path, err)
				}
				if string(data) != want {
					t.Fatalf("%s = %q, want %q", path, data, want)
				}
			}
			if runtime.GOOS != "windows" {
				checkExecutable(t, got.EntryPath)
				if label == "adapter" {
					checkExecutable(t, filepath.Join(wantDir, "private/core"))
				}
				info, err := os.Stat(filepath.Join(wantDir, "assets/a.txt"))
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode()&0o111 != 0 {
					t.Fatalf("resource file became executable: %v", info.Mode())
				}
			}

			// A caller that already hashed the zip passes it in; the result must
			// match and no rehash is required.
			second, err := Extract(zipPath, root, "demo", "1.2.0", ExtractOptions{
				Label:       label,
				Entry:       "bin/entry",
				Private:     privateFor(label),
				PackageHash: wantPackageHash,
			})
			if err != nil {
				t.Fatalf("extract with precomputed hash: %v", err)
			}
			if second.PackageHash != wantPackageHash {
				t.Fatalf("precomputed package hash = %q, want %q", second.PackageHash, wantPackageHash)
			}
		})
	}
}

func checkExecutable(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("%s is not executable: %v", path, info.Mode())
	}
}

func TestSafeArchivePath(t *testing.T) {
	accept := map[string]string{
		"":          "",
		".":         "",
		"a/b.txt":   "a/b.txt",
		"./a/b.txt": "a/b.txt",
		`a\b.txt`:   "a/b.txt", // backslashes are separators, not rejected
		"a/./b":     "a/b",
	}
	for _, label := range labels {
		for input, want := range accept {
			got, err := SafeArchivePath(label, input)
			if err != nil {
				t.Fatalf("%s: SafeArchivePath(%q) error = %v", label, input, err)
			}
			if got != want {
				t.Fatalf("%s: SafeArchivePath(%q) = %q, want %q", label, input, got, want)
			}
		}
		reject := map[string]string{
			"../x":      "leaves the package",
			`..\x`:      "leaves the package",
			"a/../../x": "leaves the package",
			"/x":        "is absolute",
			`\x`:        "is absolute",
			"C:x":       "is absolute",
			`C:\x`:      "is absolute",
		}
		for input, phrase := range reject {
			_, err := SafeArchivePath(label, input)
			if err == nil {
				t.Fatalf("%s: SafeArchivePath(%q) was accepted", label, input)
			}
			if !strings.Contains(err.Error(), label+" package path") ||
				!strings.Contains(err.Error(), phrase) {
				t.Fatalf("%s: SafeArchivePath(%q) error = %v", label, input, err)
			}
		}
	}
}

func TestExtractRejectsUnsafeArchivePaths(t *testing.T) {
	cases := map[string]string{
		"../evil.txt": "leaves the package",
		`..\evil.txt`: "leaves the package",
		"/evil.txt":   "is absolute",
		`C:\evil.txt`: "is absolute",
	}
	for _, label := range labels {
		for name, phrase := range cases {
			t.Run(label+"/"+name, func(t *testing.T) {
				files := normalFiles()
				files[name] = "evil"
				dir := t.TempDir()
				zipPath := writeZip(t, dir, "unsafe", files)
				_, err := Extract(zipPath, filepath.Join(dir, "packages"), "demo", "1.2.0", ExtractOptions{
					Label: label,
					Entry: "bin/entry",
				})
				if err == nil {
					t.Fatal("unsafe archive path was accepted")
				}
				if !strings.Contains(err.Error(), label+" package path") ||
					!strings.Contains(err.Error(), phrase) {
					t.Fatalf("error = %v", err)
				}
				if _, statErr := os.Stat(PackageDir(filepath.Join(dir, "packages"), "demo", "1.2.0")); !os.IsNotExist(statErr) {
					t.Fatalf("partial package was left behind: %v", statErr)
				}
			})
		}
	}
}

func TestExtractRejectsSymlink(t *testing.T) {
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "symlink.zip")
			stream, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			writer := zip.NewWriter(stream)
			document, err := writer.Create("pkg.json")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = document.Write([]byte(`{}`))
			header := &zip.FileHeader{Name: "bin/entry", Method: zip.Deflate}
			header.SetMode(os.ModeSymlink | 0o777)
			link, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = link.Write([]byte("../../other"))
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if err := stream.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = Extract(path, filepath.Join(dir, "packages"), "demo", "1.2.0", ExtractOptions{
				Label: label,
				Entry: "bin/entry",
			})
			if err == nil {
				t.Fatal("symlink entry was accepted")
			}
			if want := label + " package entry \"bin/entry\" is a symlink"; err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestExtractRejectsOversizedDeclaredEntry(t *testing.T) {
	// The archive declares more than the per-file limit but carries one byte, so
	// the limit check fires before any bulk write.
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			payload := []byte("x")
			header := &zip.FileHeader{Name: "bin/big", Method: zip.Store}
			header.CompressedSize64 = uint64(len(payload))
			header.UncompressedSize64 = MaxFileBytes + 1
			header.CRC32 = crc32.ChecksumIEEE(payload)
			zipPath := writeRawZip(t, dir, "oversized", header, payload)
			_, err := Extract(zipPath, filepath.Join(dir, "packages"), "demo", "1.2.0", ExtractOptions{
				Label: label,
				Entry: "bin/entry",
			})
			if err == nil {
				t.Fatal("oversized entry was accepted")
			}
			if want := label + " package entry \"bin/big\" is too large"; err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestExtractFileRejectsDeclaredSizeMismatch(t *testing.T) {
	// A lying central directory must never yield a silently truncated file.
	// On the Go standard library the zip reader itself catches the lie first
	// (checksumReader returns ErrFormat once more bytes arrive than declared),
	// so ExtractFile returns an error rather than its own mismatch message.
	// Either way the call fails, which is what the installers rely on.
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			dir := t.TempDir()
			payload := []byte("longer than the declared one byte")
			header := &zip.FileHeader{Name: "bin/entry", Method: zip.Store}
			header.CompressedSize64 = uint64(len(payload))
			header.UncompressedSize64 = 1
			header.CRC32 = crc32.ChecksumIEEE(payload)
			zipPath := writeRawZip(t, dir, "mismatch", header, payload)
			reader, err := zip.OpenReader(zipPath)
			if err != nil {
				t.Fatal(err)
			}
			var file *zip.File
			for _, candidate := range reader.File {
				if candidate.Name == "bin/entry" {
					file = candidate
				}
			}
			if file == nil {
				reader.Close()
				t.Fatal("entry not found in test archive")
			}
			if _, err := ExtractFile(label, file, filepath.Join(dir, "entry.bin")); err == nil {
				reader.Close()
				t.Fatal("declared size mismatch was accepted")
			}
			reader.Close()

			// Extract must reject the same archive and leave no package behind.
			if _, err := Extract(zipPath, filepath.Join(dir, "packages"), "demo", "1.2.0", ExtractOptions{
				Label: label,
				Entry: "bin/entry",
			}); err == nil {
				t.Fatal("Extract accepted a declared size mismatch")
			}
			if _, err := os.Stat(PackageDir(filepath.Join(dir, "packages"), "demo", "1.2.0")); !os.IsNotExist(err) {
				t.Fatalf("partial package was left behind: %v", err)
			}
		})
	}
}

func TestExtractRejectsTooManyEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "many.zip")
	stream, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(stream)
	for index := 0; index <= MaxEntries; index++ { // one past the limit
		entry, err := writer.Create("entry-" + strconv.Itoa(index))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := stream.Close(); err != nil {
		t.Fatal(err)
	}
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			_, err := Extract(path, filepath.Join(t.TempDir(), "packages"), "demo", "1.2.0", ExtractOptions{
				Label: label,
				Entry: "entry-0000-0",
			})
			if err == nil {
				t.Fatal("archive over the entry limit was accepted")
			}
			if !strings.Contains(err.Error(), label+" package has more than") {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

func TestExtractRequiresEntryAndPrivate(t *testing.T) {
	for _, label := range labels {
		t.Run(label+"/missing entry", func(t *testing.T) {
			dir := t.TempDir()
			zipPath := writeZip(t, dir, "no-entry", map[string]string{"other.txt": "x"})
			_, err := Extract(zipPath, filepath.Join(dir, "packages"), "demo", "1.2.0", ExtractOptions{
				Label: label,
				Entry: "bin/entry",
			})
			if err == nil {
				t.Fatal("package without its entry was accepted")
			}
			if want := label + " entry \"bin/entry\" is not in the package"; err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
		t.Run(label+"/missing private", func(t *testing.T) {
			dir := t.TempDir()
			zipPath := writeZip(t, dir, "no-private", map[string]string{
				"pkg.json":  `{}`,
				"bin/entry": "binary",
			})
			_, err := Extract(zipPath, filepath.Join(dir, "packages"), "demo", "1.2.0", ExtractOptions{
				Label:   label,
				Entry:   "bin/entry",
				Private: []string{"private/core"},
			})
			if err == nil {
				t.Fatal("package without its private dependency was accepted")
			}
			if want := label + " private dependency \"private/core\" is not in the package"; err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
		})
	}
}

func TestVerifyExecutable(t *testing.T) {
	for _, label := range labels {
		t.Run(label, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "entry")
			if err := os.WriteFile(path, []byte("binary"), 0o755); err != nil {
				t.Fatal(err)
			}
			hash, err := HashFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := VerifyExecutable(label, path, hash); err != nil {
				t.Fatalf("verify: %v", err)
			}
			if err := os.WriteFile(path, []byte("tampered"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := VerifyExecutable(label, path, hash); err == nil {
				t.Fatal("tampered executable passed verification")
			} else if want := label + " executable hash changed since install"; err.Error() != want {
				t.Fatalf("error = %q, want %q", err, want)
			}
			if err := VerifyExecutable(label, path, ""); err == nil {
				t.Fatal("empty expected hash passed verification")
			}
		})
	}
}

// TestLimitPredicates covers the package, per-file and total thresholds. The
// shared Extract cannot be driven past the 256 MiB / 512 MiB limits with a
// small fixture, so the boundary predicates are tested directly; Extract itself
// is covered for the entry-count and per-entry limits above.
func TestLimitPredicates(t *testing.T) {
	if PackageTooLarge(MaxPackageBytes) || !PackageTooLarge(MaxPackageBytes+1) {
		t.Fatal("package size limit check is wrong")
	}
	if EntryTooLarge(MaxFileBytes) || !EntryTooLarge(MaxFileBytes+1) {
		t.Fatal("entry size limit check is wrong")
	}
	if TotalTooLarge(MaxTotalBytes) || !TotalTooLarge(MaxTotalBytes+1) {
		t.Fatal("total size limit check is wrong")
	}
}

func TestLimitsMatchHostlimits(t *testing.T) {
	if MaxPackageBytes != hostlimits.PackageMaxBytes ||
		MaxFileBytes != hostlimits.PackageFileMaxBytes ||
		MaxTotalBytes != hostlimits.PackageTotalMaxBytes ||
		MaxEntries != hostlimits.PackageMaxEntries ||
		MaxManifestSize != hostlimits.PackageManifestMaxBytes {
		t.Fatal("pkgarchive limits drifted from internal/hostlimits")
	}
}
