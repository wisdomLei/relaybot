// Package adapterpkg installs an adapter package: a zip containing adapter.json,
// the public entry executable and private runtime files. Installation only reads
// files and writes them under the host package directory; it never executes
// adapter code.
package adapterpkg

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/pkgarchive"
)

// archiveLabel prefixes adapter package errors. Plugin packages use "plugin";
// the shared archive primitives take the label as a parameter so both keep
// their exact wording.
const archiveLabel = "adapter"

// Package limits match the plugin package limits. They bound what an
// administrator uploads and what the panel previews; a package over the limit
// is rejected before extraction. The values are defined once in
// internal/pkgarchive (which sources them from internal/hostlimits).
const (
	MaxPackageBytes = pkgarchive.MaxPackageBytes
	MaxFileBytes    = pkgarchive.MaxFileBytes
	MaxTotalBytes   = pkgarchive.MaxTotalBytes
	MaxEntries      = pkgarchive.MaxEntries
	MaxManifestSize = pkgarchive.MaxManifestSize
)

// Package protocol and type. adapter.json must declare both exactly.
const (
	PackageProtocol = "relaybot.pkg/v1"
	PackageType     = "adapter"
)

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)

// Platform is the host platform an adapter binary targets. A package for a
// different platform is rejected before installation.
type Platform struct {
	OS   string `json:"os"`
	Arch string `json:"arch"`
}

// Match reports whether the package targets the running host.
func (p Platform) Match() bool {
	return p.OS == runtime.GOOS && p.Arch == runtime.GOARCH
}

// ChannelPreview is one channel the adapter manifest declares. Only identity
// is previewed; account state comes from the live session after registration.
type ChannelPreview struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// Package is the host-side view of one installed adapter package.
type Package struct {
	ID             string
	Version        string
	DisplayName    string
	Entry          string // absolute path inside the installed package
	Args           []string
	Env            map[string]string
	Autostart      bool
	Manifest       json.RawMessage
	PackageHash    string
	ExecutableHash string
	Dir            string
	Platform       Platform
	Private        []string // cleaned slash-relative paths inside the package
}

// Preview is what the panel shows before installing: the package identity,
// platform, manifest channels and hashes. Nothing is extracted or executed.
type Preview struct {
	ID                  string
	Version             string
	DisplayName         string
	Entry               string
	Args                []string
	Autostart           bool
	Platform            Platform
	Protocol            string // package protocol, always relaybot.pkg/v1
	ManifestProtocol    string // extension manifest protocol, e.g. relaybot.ext/v1
	Channels            []ChannelPreview
	PackageSize         int64
	PackageHash         string
	PrivateDependencies []string
}

type installManifest struct {
	Protocol    string            `json:"protocol"`
	Type        string            `json:"type"`
	ID          string            `json:"id"`
	Version     string            `json:"version"`
	DisplayName string            `json:"displayName"`
	Entry       string            `json:"entry"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	// Autostart is a pointer so "omitted" can differ from an explicit false.
	// Adapters default to autostart on: a host restart should resume message
	// flow without anyone clicking start.
	Autostart *bool           `json:"autostart"`
	Platform  Platform        `json:"platform"`
	Manifest  json.RawMessage `json:"manifest"`
	Private   []string        `json:"private"`
}

// autostart resolves the manifest's optional flag. An adapter that does not
// mention it starts with the host: losing message flow on every restart is the
// worse default for a channel bridge. A package may still opt out explicitly.
func (m installManifest) autostart() bool {
	if m.Autostart == nil {
		return true
	}
	return *m.Autostart
}

// Inspect reads adapter.json from an uploaded zip without extracting anything.
// It validates the package contract but not the host platform; PreviewPackage
// and Install add the platform check.
func Inspect(zipPath string) (installManifest, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return installManifest{}, fmt.Errorf("open adapter package: %w", err)
	}
	defer reader.Close()
	for _, file := range reader.File {
		if file.Name != "adapter.json" {
			continue
		}
		if file.UncompressedSize64 > MaxManifestSize {
			return installManifest{}, errors.New("adapter.json is too large")
		}
		stream, err := file.Open()
		if err != nil {
			return installManifest{}, err
		}
		raw, err := io.ReadAll(io.LimitReader(stream, MaxManifestSize+1))
		stream.Close()
		if err != nil {
			return installManifest{}, err
		}
		var document installManifest
		if err := json.Unmarshal(raw, &document); err != nil {
			return installManifest{}, fmt.Errorf("decode adapter.json: %w", err)
		}
		if err := normalizeManifest(&document); err != nil {
			return installManifest{}, err
		}
		if err := validateManifest(document); err != nil {
			return installManifest{}, err
		}
		return document, nil
	}
	return installManifest{}, errors.New("adapter package has no adapter.json")
}

// PreviewPackage validates a package without extracting or executing it. A
// package built for another OS or architecture is rejected with both values in
// the error so the administrator can pick the right download.
func PreviewPackage(zipPath string) (Preview, error) {
	info, err := os.Stat(zipPath)
	if err != nil {
		return Preview{}, err
	}
	if packageTooLarge(info.Size()) {
		return Preview{}, fmt.Errorf("adapter package exceeds %d MiB", MaxPackageBytes>>20)
	}
	document, err := Inspect(zipPath)
	if err != nil {
		return Preview{}, err
	}
	if err := checkPlatform(document.Platform); err != nil {
		return Preview{}, err
	}
	entry, err := safeArchivePath(document.Entry)
	if err != nil {
		return Preview{}, err
	}
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return Preview{}, fmt.Errorf("open adapter package: %w", err)
	}
	defer reader.Close()
	if len(reader.File) > MaxEntries {
		return Preview{}, fmt.Errorf("adapter package has more than %d entries", MaxEntries)
	}
	if err := validateArchiveContents(reader.File, entry, document.Private); err != nil {
		return Preview{}, err
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(document.Manifest, &manifest); err != nil {
		return Preview{}, err
	}
	channels := make([]ChannelPreview, 0, len(manifest.Channels))
	for _, descriptor := range manifest.Channels {
		channels = append(channels, ChannelPreview{ID: descriptor.ID, Name: descriptor.Name})
	}
	hash, err := pkgarchive.HashFile(zipPath)
	if err != nil {
		return Preview{}, err
	}
	return Preview{
		ID: document.ID, Version: document.Version, DisplayName: document.DisplayName,
		Entry: document.Entry, Args: document.Args, Autostart: document.autostart(),
		Platform: document.Platform, Protocol: document.Protocol,
		ManifestProtocol: manifest.Protocol, Channels: channels,
		PackageSize: info.Size(), PackageHash: hash,
		PrivateDependencies: append([]string(nil), document.Private...),
	}, nil
}

// Install extracts a validated package into root/<id>/<version> and returns its
// hashes. Existing files for the same version are replaced atomically: the new
// tree is extracted first and then renamed into place. Nothing is executed.
func Install(zipPath, root string) (Package, error) {
	info, err := os.Stat(zipPath)
	if err != nil {
		return Package{}, err
	}
	if packageTooLarge(info.Size()) {
		return Package{}, fmt.Errorf("adapter package exceeds %d MiB", MaxPackageBytes>>20)
	}
	archiveHash, err := pkgarchive.HashFile(zipPath)
	if err != nil {
		return Package{}, err
	}
	document, err := Inspect(zipPath)
	if err != nil {
		return Package{}, err
	}
	if err := checkPlatform(document.Platform); err != nil {
		return Package{}, err
	}
	// Entry and private were normalised and written back by normalizeManifest;
	// Extract uses them as given and does not rewrite them again.
	extracted, err := pkgarchive.Extract(zipPath, root, document.ID, document.Version,
		pkgarchive.ExtractOptions{
			Label:       archiveLabel,
			Entry:       document.Entry,
			Private:     document.Private,
			PackageHash: archiveHash,
		})
	if err != nil {
		return Package{}, err
	}
	return Package{
		ID:             document.ID,
		Version:        document.Version,
		DisplayName:    document.DisplayName,
		Entry:          extracted.EntryPath,
		Args:           document.Args,
		Env:            document.Env,
		Autostart:      document.autostart(),
		Manifest:       document.Manifest,
		PackageHash:    extracted.PackageHash,
		ExecutableHash: extracted.ExecutableHash,
		Dir:            extracted.Dir,
		Platform:       document.Platform,
		Private:        append([]string(nil), document.Private...),
	}, nil
}

// PackageDir is the directory Install writes for one id/version.
func PackageDir(root, id, version string) string {
	return pkgarchive.PackageDir(root, id, version)
}

func normalizeManifest(document *installManifest) error {
	document.Protocol = strings.TrimSpace(document.Protocol)
	document.Type = strings.TrimSpace(document.Type)
	document.Platform.OS = strings.ToLower(strings.TrimSpace(document.Platform.OS))
	document.Platform.Arch = strings.ToLower(strings.TrimSpace(document.Platform.Arch))
	entry, err := safeArchivePath(document.Entry)
	if err != nil {
		return err
	}
	document.Entry = entry
	private := make([]string, 0, len(document.Private))
	for _, value := range document.Private {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		cleaned, err := safeArchivePath(value)
		if err != nil {
			return fmt.Errorf("adapter private dependency: %w", err)
		}
		if cleaned == "" {
			return fmt.Errorf("adapter private dependency %q is empty", value)
		}
		private = append(private, cleaned)
	}
	document.Private = private
	return nil
}

func validateManifest(document installManifest) error {
	if document.Protocol != PackageProtocol {
		return fmt.Errorf("adapter package protocol %q is not %q",
			document.Protocol, PackageProtocol)
	}
	if document.Type != PackageType {
		return fmt.Errorf("adapter package type %q is not %q", document.Type, PackageType)
	}
	if !idPattern.MatchString(document.ID) {
		return fmt.Errorf("invalid adapter id %q", document.ID)
	}
	if strings.TrimSpace(document.Version) == "" {
		return errors.New("adapter.json has no version")
	}
	if strings.ContainsAny(document.Version, `/\`) || document.Version == "." || document.Version == ".." {
		return fmt.Errorf("invalid adapter version %q", document.Version)
	}
	entry, err := safeArchivePath(document.Entry)
	if err != nil {
		return err
	}
	if entry == "" || entry != strings.TrimPrefix(filepath.ToSlash(document.Entry), "./") {
		return errors.New("adapter entry must be a relative file path")
	}
	if document.Platform.OS == "" || document.Platform.Arch == "" {
		return errors.New("adapter.json must declare platform.os and platform.arch")
	}
	if len(document.Manifest) == 0 {
		return errors.New("adapter.json has no manifest")
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(document.Manifest, &manifest); err != nil {
		return fmt.Errorf("decode adapter manifest: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return err
	}
	if manifest.Kind != protocol.KindAdapter {
		return fmt.Errorf("adapter manifest kind %q is not %q", manifest.Kind, protocol.KindAdapter)
	}
	if manifest.ID != document.ID {
		return fmt.Errorf("manifest id %q does not match adapter id %q", manifest.ID, document.ID)
	}
	if manifest.Version != document.Version {
		return fmt.Errorf("manifest version %q does not match package version %q",
			manifest.Version, document.Version)
	}
	seen := make(map[string]bool, len(document.Private))
	for _, value := range document.Private {
		cleaned, err := safeArchivePath(value)
		if err != nil {
			return fmt.Errorf("adapter private dependency: %w", err)
		}
		if cleaned == "" {
			return fmt.Errorf("adapter private dependency %q is empty", value)
		}
		if cleaned == entry {
			return fmt.Errorf("adapter entry %q must not also be private", value)
		}
		if seen[cleaned] {
			return fmt.Errorf("duplicate adapter private dependency %q", value)
		}
		seen[cleaned] = true
	}
	return nil
}

func checkPlatform(platform Platform) error {
	if !platform.Match() {
		return fmt.Errorf("adapter package targets %s/%s, host is %s/%s",
			platform.OS, platform.Arch, runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// validateArchiveContents checks every name is safe and that the public entry
// and every private dependency are regular files inside the archive.
func validateArchiveContents(files []*zip.File, entry string, private []string) error {
	found := make(map[string]bool, len(files))
	for _, file := range files {
		name, err := safeArchivePath(file.Name)
		if err != nil {
			return err
		}
		if name == "" || file.FileInfo().IsDir() {
			continue
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("adapter package entry %q is a symlink", file.Name)
		}
		found[name] = true
	}
	if !found[entry] {
		return fmt.Errorf("adapter entry %q is not in the package", entry)
	}
	for _, value := range private {
		if !found[value] {
			return fmt.Errorf("adapter private dependency %q is not in the package", value)
		}
	}
	return nil
}

func packageTooLarge(size int64) bool { return pkgarchive.PackageTooLarge(size) }

func entryTooLarge(size uint64) bool { return pkgarchive.EntryTooLarge(size) }

func totalTooLarge(size int64) bool { return pkgarchive.TotalTooLarge(size) }

// safeArchivePath rejects absolute paths, parent traversal and Windows volume
// syntax. It returns the cleaned slash-relative path.
func safeArchivePath(name string) (string, error) {
	return pkgarchive.SafeArchivePath(archiveLabel, name)
}

func extractFile(file *zip.File, target string) (int64, error) {
	return pkgarchive.ExtractFile(archiveLabel, file, target)
}

// VerifyExecutable compares the on-disk entry file with the hash recorded at
// install time. The host calls it before every start.
func VerifyExecutable(path, expected string) error {
	return pkgarchive.VerifyExecutable(archiveLabel, path, expected)
}
