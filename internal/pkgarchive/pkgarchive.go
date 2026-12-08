// Package pkgarchive holds the archive primitives shared by adapter and plugin
// package installers: path validation, entry extraction, hashing and the
// atomic unpack-into-root step. The two installers keep their own manifest
// rules, preview checks and platform checks; only the mechanics that were
// byte-for-byte identical live here.
//
// Every error message takes a label ("adapter" or "plugin") supplied by the
// caller, so the wording each caller's users see is unchanged.
package pkgarchive

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wisdomLei/relaybot/internal/hostlimits"
)

// Package limits. The values live in internal/hostlimits so `relaybot limits
// --json` exports the same numbers the installers enforce.
const (
	MaxPackageBytes = hostlimits.PackageMaxBytes
	MaxFileBytes    = hostlimits.PackageFileMaxBytes
	MaxTotalBytes   = hostlimits.PackageTotalMaxBytes
	MaxEntries      = hostlimits.PackageMaxEntries
	MaxManifestSize = hostlimits.PackageManifestMaxBytes
)

// PackageTooLarge reports whether an uploaded zip is over the package limit.
func PackageTooLarge(size int64) bool { return size > MaxPackageBytes }

// EntryTooLarge reports whether one declared zip entry is over the file limit.
func EntryTooLarge(size uint64) bool { return size > MaxFileBytes }

// TotalTooLarge reports whether the bytes extracted so far are over the total
// limit.
func TotalTooLarge(size int64) bool { return size > MaxTotalBytes }

// SafeArchivePath rejects absolute paths, parent traversal and Windows volume
// syntax. It returns the cleaned slash-relative path. The label ("adapter" or
// "plugin") only shapes the error message.
func SafeArchivePath(label, name string) (string, error) {
	name = strings.TrimSpace(strings.ReplaceAll(name, `\`, "/"))
	if name == "" || name == "." {
		return "", nil
	}
	if strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return "", fmt.Errorf("%s package path %q is absolute", label, name)
	}
	cleaned := filepath.ToSlash(filepath.Clean(name))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%s package path %q leaves the package", label, name)
	}
	return cleaned, nil
}

// ExtractFile writes one zip entry to target. It reads one byte beyond the
// limit so an expansion is detected and reported, then compares the actual
// stream length with the declared size: a truncated stream is an error, never a
// silently accepted short file.
func ExtractFile(label string, file *zip.File, target string) (int64, error) {
	stream, err := file.Open()
	if err != nil {
		return 0, err
	}
	defer stream.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	written, copyErr := io.Copy(out, io.LimitReader(stream, MaxFileBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return written, copyErr
	}
	if closeErr != nil {
		return written, closeErr
	}
	if written > MaxFileBytes {
		return written, fmt.Errorf("%s package entry %q is too large", label, file.Name)
	}
	if uint64(written) != file.UncompressedSize64 {
		return written, fmt.Errorf("%s package entry %q declares %d bytes but expands to %d",
			label, file.Name, file.UncompressedSize64, written)
	}
	return written, nil
}

// HashFile returns the lowercase hex SHA-256 of a file.
func HashFile(path string) (string, error) {
	stream, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, stream); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// VerifyExecutable compares the on-disk entry file with the hash recorded at
// install time. An empty expected hash never matches.
func VerifyExecutable(label, path, expected string) error {
	actual, err := HashFile(path)
	if err != nil {
		return err
	}
	if expected == "" || actual != expected {
		return fmt.Errorf("%s executable hash changed since install", label)
	}
	return nil
}

// PackageDir is the directory an install writes for one id/version.
func PackageDir(root, id, version string) string {
	return filepath.Join(root, id, version)
}

// ExtractOptions configures Extract. Entry is the archive-relative entry path
// the caller has already validated and normalised (or left raw, as plugin
// packages do); Extract does not rewrite it. Private lists optional private
// dependencies that must exist in the archive and become executable.
type ExtractOptions struct {
	Label   string
	Entry   string
	Private []string
	// PackageHash is the zip hash the caller computed before Inspect. When
	// empty, Extract hashes the zip itself before extracting. Either way the
	// hash is available before the first byte is written.
	PackageHash string
}

// Extracted is the result of one successful extraction.
type Extracted struct {
	Dir            string
	EntryPath      string
	PackageHash    string
	ExecutableHash string
}

// Extract unpacks a validated package into root/<id>/<version> and returns its
// hashes. The new tree is extracted into a temporary directory first and then
// renamed into place, so an existing version is replaced atomically. Nothing is
// executed.
func Extract(zipPath, root, id, version string, opts ExtractOptions) (Extracted, error) {
	packageHash := opts.PackageHash
	if packageHash == "" {
		var err error
		if packageHash, err = HashFile(zipPath); err != nil {
			return Extracted{}, err
		}
	}
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return Extracted{}, err
	}
	defer reader.Close()
	if len(reader.File) > MaxEntries {
		return Extracted{}, fmt.Errorf("%s package has more than %d entries", opts.Label, MaxEntries)
	}
	destRoot := filepath.Join(root, id)
	if err := os.MkdirAll(destRoot, 0o700); err != nil {
		return Extracted{}, err
	}
	temp, err := os.MkdirTemp(destRoot, ".install-")
	if err != nil {
		return Extracted{}, err
	}
	defer func() { _ = os.RemoveAll(temp) }()

	seen := make(map[string]bool, len(opts.Private)+1)
	var total int64
	foundEntry := false
	for _, file := range reader.File {
		name, err := SafeArchivePath(opts.Label, file.Name)
		if err != nil {
			return Extracted{}, err
		}
		if name == "" {
			continue
		}
		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(filepath.Join(temp, name), 0o700); err != nil {
				return Extracted{}, err
			}
			continue
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return Extracted{}, fmt.Errorf("%s package entry %q is a symlink", opts.Label, file.Name)
		}
		if EntryTooLarge(file.UncompressedSize64) {
			return Extracted{}, fmt.Errorf("%s package entry %q is too large", opts.Label, file.Name)
		}
		target := filepath.Join(temp, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return Extracted{}, err
		}
		written, err := ExtractFile(opts.Label, file, target)
		if err != nil {
			return Extracted{}, err
		}
		// Count the bytes actually written, not the central-directory value: a
		// malformed header must not under-report a deflate expansion.
		total += written
		if TotalTooLarge(total) {
			return Extracted{}, fmt.Errorf("%s package expands beyond the size limit", opts.Label)
		}
		seen[name] = true
		if name == opts.Entry {
			foundEntry = true
		}
	}
	if !foundEntry {
		return Extracted{}, fmt.Errorf("%s entry %q is not in the package", opts.Label, opts.Entry)
	}
	for _, private := range opts.Private {
		if !seen[private] {
			return Extracted{}, fmt.Errorf("%s private dependency %q is not in the package",
				opts.Label, private)
		}
	}
	entryPath := filepath.Join(temp, opts.Entry)
	// Zip files written on Windows often carry no executable bit. The entry and
	// declared private binaries are executables by contract, so set the mode
	// explicitly instead of trusting the archive metadata. On Windows chmod is a
	// no-op.
	if err := os.Chmod(entryPath, 0o755); err != nil {
		return Extracted{}, err
	}
	for _, private := range opts.Private {
		if err := os.Chmod(filepath.Join(temp, private), 0o755); err != nil {
			return Extracted{}, err
		}
	}
	executableHash, err := HashFile(entryPath)
	if err != nil {
		return Extracted{}, err
	}
	dest := filepath.Join(destRoot, version)
	if err := os.RemoveAll(dest); err != nil {
		return Extracted{}, err
	}
	if err := os.Rename(temp, dest); err != nil {
		return Extracted{}, err
	}
	return Extracted{
		Dir:            dest,
		EntryPath:      filepath.Join(dest, opts.Entry),
		PackageHash:    packageHash,
		ExecutableHash: executableHash,
	}, nil
}
