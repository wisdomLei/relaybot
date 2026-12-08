// Package pluginpkg installs a plugin package: a zip containing plugin.json,
// the executable and assets. Installation only reads files and writes them
// under the host package directory; it never executes plugin code.
package pluginpkg

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/wisdomLei/relaybot/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/hostlimits"
)

// Package limits. They bound what an administrator upload and what the panel
// previews; a package over the limit is rejected before extraction. The values
// live in internal/hostlimits so `relaybot limits --json` exports the same
// numbers the installer enforces.
const (
	MaxPackageBytes = hostlimits.PackageMaxBytes
	MaxFileBytes    = hostlimits.PackageFileMaxBytes
	MaxTotalBytes   = hostlimits.PackageTotalMaxBytes
	MaxEntries      = hostlimits.PackageMaxEntries
	MaxManifestSize = hostlimits.PackageManifestMaxBytes
)

// Plugin runtimes. A process plugin is launched as a child executable; a
// script plugin runs inside the runner through an engine. "process" is the
// default so packages written before script plugins existed keep working.
const (
	RuntimeProcess = "process"
	RuntimeScript  = "script"
	EngineJS       = "js"

	// MaxScriptTimeoutMs is the largest invocation timeout a script package may
	// declare. It is shorter than the host's 2-minute delivery TTL, and packages
	// asking for more are rejected at install rather than silently clamped.
	MaxScriptTimeoutMs = hostlimits.InvocationTimeoutMsMax
)

// Limits are the sandbox quotas a script plugin declares. Zero values mean the
// engine default; negative values are rejected at install time.
type Limits struct {
	TimeoutMs        int `json:"timeoutMs,omitempty"`
	MemoryMb         int `json:"memoryMb,omitempty"`
	MaxResponseBytes int `json:"maxResponseBytes,omitempty"`
}

// Permissions are the sandbox capabilities a script plugin may use. These are
// separate from the protocol manifest's host-service permissions: network is
// the outbound host allowlist and storage enables ctx.storage.
type Permissions struct {
	Network []string `json:"network,omitempty"`
	Storage bool     `json:"storage,omitempty"`
}

var idPattern = regexp.MustCompile(protocol.PluginIDPattern)

// SemverPattern is Semantic Versioning 2.0.0 without build-metadata ordering:
// major.minor.patch, optional -prerelease, optional +build. It is exported as
// a string for `relaybot spec --json`, which the plugin SDK uses to generate
// its schema; the compiled copy below is what install enforces.
const SemverPattern = `^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)` +
	`(?:-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?` +
	`(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`

// semverPattern is SemverPattern compiled for package checks. Package directory
// names and upgrade decisions rely on the version being parseable, so a
// non-semver version is rejected at install instead of being taken verbatim.
var semverPattern = regexp.MustCompile(SemverPattern)

var hostnamePattern = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9.-]{0,251}[a-zA-Z0-9])?$`)

// Package is the host-side view of one installed plugin package.
type Package struct {
	ID             string
	Version        string
	DisplayName    string
	Entry          string
	Args           []string
	Env            map[string]string
	Autostart      bool
	Manifest       json.RawMessage
	PackageHash    string
	ExecutableHash string
	Dir            string
	Runtime        string
	Engine         string
	Limits         Limits
	Permissions    Permissions
}

type installManifest struct {
	ID          string            `json:"id"`
	Version     string            `json:"version"`
	DisplayName string            `json:"displayName"`
	Entry       string            `json:"entry"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	Autostart   bool              `json:"autostart"`
	Manifest    json.RawMessage   `json:"manifest"`
	Runtime     string            `json:"runtime"`
	Engine      string            `json:"engine"`
	Limits      Limits            `json:"limits"`
	Permissions Permissions       `json:"permissions"`
}

// Inspect reads plugin.json from an uploaded zip without extracting anything.
// The panel uses it to preview permissions and the entry point.
func Inspect(zipPath string) (installManifest, error) {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return installManifest{}, fmt.Errorf("open plugin package: %w", err)
	}
	defer reader.Close()
	for _, file := range reader.File {
		if file.Name != "plugin.json" {
			continue
		}
		if file.UncompressedSize64 > MaxManifestSize {
			return installManifest{}, errors.New("plugin.json is too large")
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
			return installManifest{}, fmt.Errorf("decode plugin.json: %w", err)
		}
		normalizeInstallManifest(&document)
		if err := validateManifest(document); err != nil {
			return installManifest{}, err
		}
		return document, nil
	}
	return installManifest{}, errors.New("plugin package has no plugin.json")
}

// Preview is what the panel shows before installing: the manifest contents and
// the package hashes. Nothing is extracted or executed.
type Preview struct {
	ID             string
	Version        string
	DisplayName    string
	Entry          string
	Args           []string
	AccessMode     string
	DataScope      string
	SendScope      string
	Permissions    []string
	Events         []string
	Tools          []protocol.ToolDescriptor
	SettingsSchema json.RawMessage
	PackageSize    int64
	PackageHash    string
	// Runtime metadata for script packages. Process packages report
	// runtime="process" and empty engine/limits/permissions.
	Runtime            string      `json:"runtime"`
	Engine             string      `json:"engine,omitempty"`
	Limits             Limits      `json:"limits"`
	RuntimePermissions Permissions `json:"runtimePermissions"`
}

func PreviewPackage(zipPath string) (Preview, error) {
	info, err := os.Stat(zipPath)
	if err != nil {
		return Preview{}, err
	}
	if info.Size() > MaxPackageBytes {
		return Preview{}, fmt.Errorf("plugin package exceeds %d MiB", MaxPackageBytes>>20)
	}
	document, err := Inspect(zipPath)
	if err != nil {
		return Preview{}, err
	}
	entry, err := safeArchivePath(document.Entry)
	if err != nil {
		return Preview{}, err
	}
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return Preview{}, fmt.Errorf("open plugin package: %w", err)
	}
	foundEntry := false
	for _, file := range reader.File {
		name, err := safeArchivePath(file.Name)
		if err != nil {
			reader.Close()
			return Preview{}, err
		}
		if name == entry && !file.FileInfo().IsDir() {
			foundEntry = true
		}
	}
	reader.Close()
	if !foundEntry {
		return Preview{}, fmt.Errorf("plugin entry %q is not in the package", document.Entry)
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(document.Manifest, &manifest); err != nil {
		return Preview{}, err
	}
	hash, err := hashFile(zipPath)
	if err != nil {
		return Preview{}, err
	}
	preview := Preview{
		ID: document.ID, Version: document.Version, DisplayName: document.DisplayName,
		Entry: document.Entry, Args: document.Args,
		AccessMode: manifest.AccessMode(), DataScope: manifest.DataScope(), SendScope: manifest.SendScope(),
		Permissions: manifest.Permissions, Events: manifest.Events, Tools: manifest.Tools,
		PackageSize: info.Size(), PackageHash: hash,
		Runtime: document.Runtime, Engine: document.Engine,
		Limits: document.Limits, RuntimePermissions: document.Permissions,
	}
	if manifest.Settings != nil {
		preview.SettingsSchema = manifest.Settings.Schema
	}
	return preview, nil
}

// Install extracts a validated package into root/<id>/<version> and returns its
// hashes. Existing files for the same version are replaced atomically: the new
// tree is extracted first and then renamed into place.
func Install(zipPath, root string) (Package, error) {
	info, err := os.Stat(zipPath)
	if err != nil {
		return Package{}, err
	}
	if info.Size() > MaxPackageBytes {
		return Package{}, fmt.Errorf("plugin package exceeds %d MiB", MaxPackageBytes>>20)
	}
	archiveHash, err := hashFile(zipPath)
	if err != nil {
		return Package{}, err
	}
	document, err := Inspect(zipPath)
	if err != nil {
		return Package{}, err
	}
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return Package{}, err
	}
	defer reader.Close()
	if len(reader.File) > MaxEntries {
		return Package{}, fmt.Errorf("plugin package has more than %d entries", MaxEntries)
	}
	destRoot := filepath.Join(root, document.ID)
	if err := os.MkdirAll(destRoot, 0o700); err != nil {
		return Package{}, err
	}
	temp, err := os.MkdirTemp(destRoot, ".install-")
	if err != nil {
		return Package{}, err
	}
	defer func() { _ = os.RemoveAll(temp) }()

	var total int64
	foundEntry := false
	for _, file := range reader.File {
		name, err := safeArchivePath(file.Name)
		if err != nil {
			return Package{}, err
		}
		if name == "" {
			continue
		}
		if file.FileInfo().IsDir() {
			if err := os.MkdirAll(filepath.Join(temp, name), 0o700); err != nil {
				return Package{}, err
			}
			continue
		}
		if file.Mode()&os.ModeSymlink != 0 {
			return Package{}, fmt.Errorf("plugin package entry %q is a symlink", file.Name)
		}
		if file.UncompressedSize64 > MaxFileBytes {
			return Package{}, fmt.Errorf("plugin package entry %q is too large", file.Name)
		}
		target := filepath.Join(temp, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return Package{}, err
		}
		written, err := extractFile(file, target)
		if err != nil {
			return Package{}, err
		}
		// Count what was actually written so a lying central-directory size
		// cannot hide a deflate expansion.
		total += written
		if total > MaxTotalBytes {
			return Package{}, errors.New("plugin package expands beyond the size limit")
		}
		if name == document.Entry {
			foundEntry = true
		}
	}
	if !foundEntry {
		return Package{}, fmt.Errorf("plugin entry %q is not in the package", document.Entry)
	}
	entryPath := filepath.Join(temp, document.Entry)
	// The entry is launched as a child executable on Linux too. Zip writers on
	// Windows usually omit the executable bit, so set it explicitly rather than
	// trusting the archive mode. On Windows chmod is a no-op.
	if err := os.Chmod(entryPath, 0o755); err != nil {
		return Package{}, err
	}
	executableHash, err := hashFile(entryPath)
	if err != nil {
		return Package{}, err
	}
	dest := filepath.Join(destRoot, document.Version)
	if err := os.RemoveAll(dest); err != nil {
		return Package{}, err
	}
	if err := os.Rename(temp, dest); err != nil {
		return Package{}, err
	}
	return Package{
		ID:             document.ID,
		Version:        document.Version,
		DisplayName:    document.DisplayName,
		Entry:          filepath.Join(dest, document.Entry),
		Args:           document.Args,
		Env:            document.Env,
		Autostart:      document.Autostart,
		Manifest:       document.Manifest,
		PackageHash:    archiveHash,
		ExecutableHash: executableHash,
		Dir:            dest,
		Runtime:        document.Runtime,
		Engine:         document.Engine,
		Limits:         document.Limits,
		Permissions:    document.Permissions,
	}, nil
}

// PackageDir is the directory Install writes for one id/version.
func PackageDir(root, id, version string) string {
	return filepath.Join(root, id, version)
}

// normalizeInstallManifest fills backward-compatible defaults. Older
// plugin.json files have no runtime field, so they are process packages.
func normalizeInstallManifest(document *installManifest) {
	document.Runtime = strings.ToLower(strings.TrimSpace(document.Runtime))
	if document.Runtime == "" {
		document.Runtime = RuntimeProcess
	}
	document.Engine = strings.ToLower(strings.TrimSpace(document.Engine))
	network := make([]string, 0, len(document.Permissions.Network))
	for _, host := range document.Permissions.Network {
		host = strings.TrimSpace(host)
		if host != "" {
			network = append(network, host)
		}
	}
	document.Permissions.Network = network
}

func validateManifest(document installManifest) error {
	if !idPattern.MatchString(document.ID) {
		return fmt.Errorf("invalid plugin id %q", document.ID)
	}
	if strings.TrimSpace(document.Version) == "" {
		return errors.New("plugin.json has no version")
	}
	if !semverPattern.MatchString(document.Version) {
		return fmt.Errorf("plugin version %q is not semver (expected major.minor.patch)", document.Version)
	}
	entry, err := safeArchivePath(document.Entry)
	if err != nil {
		return err
	}
	if entry == "" || entry != strings.TrimPrefix(filepath.ToSlash(document.Entry), "./") {
		return errors.New("plugin entry must be a relative file path")
	}
	if len(document.Manifest) == 0 {
		return errors.New("plugin.json has no manifest")
	}
	var manifest protocol.Manifest
	if err := json.Unmarshal(document.Manifest, &manifest); err != nil {
		return fmt.Errorf("decode plugin manifest: %w", err)
	}
	if err := manifest.Validate(); err != nil {
		return err
	}
	if manifest.ID != document.ID {
		return fmt.Errorf("manifest id %q does not match plugin id %q", manifest.ID, document.ID)
	}
	if manifest.Version != document.Version {
		return fmt.Errorf("manifest version %q does not match package version %q",
			manifest.Version, document.Version)
	}
	switch document.Runtime {
	case RuntimeProcess:
		if document.Engine != "" {
			return fmt.Errorf("plugin runtime %q must not declare an engine", RuntimeProcess)
		}
	case RuntimeScript:
		if document.Engine == "" {
			return fmt.Errorf("plugin runtime %q requires an engine", RuntimeScript)
		}
		if document.Engine != EngineJS {
			return fmt.Errorf("unsupported script engine %q", document.Engine)
		}
	default:
		return fmt.Errorf("unsupported plugin runtime %q", document.Runtime)
	}
	if document.Limits.TimeoutMs < 0 || document.Limits.MemoryMb < 0 ||
		document.Limits.MaxResponseBytes < 0 {
		return errors.New("plugin limits must not be negative")
	}
	// Reject an over-budget timeout at install instead of silently clamping it:
	// a package that asks for more would behave differently from its manifest.
	if document.Limits.TimeoutMs > MaxScriptTimeoutMs {
		return fmt.Errorf("plugin timeoutMs %d exceeds the maximum %d",
			document.Limits.TimeoutMs, MaxScriptTimeoutMs)
	}
	for _, host := range document.Permissions.Network {
		if err := validateNetworkHost(host); err != nil {
			return fmt.Errorf("plugin network permission: %w", err)
		}
	}
	return nil
}

// validateNetworkHost accepts a hostname, IP literal, or either with a port.
// Schemes, paths, credentials and wildcards are rejected: the engine requires
// an exact match against the URL hostname.
func validateNetworkHost(value string) error {
	if value == "" || len(value) > 255 {
		return fmt.Errorf("invalid host %q", value)
	}
	if strings.ContainsAny(value, `/\@?#*`) {
		return fmt.Errorf("invalid host %q", value)
	}
	if ip := net.ParseIP(value); ip != nil {
		return nil
	}
	host, port, err := net.SplitHostPort(value)
	if err == nil {
		if err := validateHostPart(host); err != nil {
			return err
		}
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return fmt.Errorf("invalid port in %q", value)
		}
		return nil
	}
	if strings.Contains(value, ":") {
		// An unbracketed IPv6 literal was handled above; anything else with a
		// colon is an invalid host:port or an unsupported scheme.
		return fmt.Errorf("invalid host %q", value)
	}
	return validateHostPart(value)
}

func validateHostPart(host string) error {
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		return nil
	}
	if host == "" || !hostnamePattern.MatchString(host) ||
		strings.Contains(host, "..") || strings.HasPrefix(host, ".") ||
		strings.HasSuffix(host, ".") {
		return fmt.Errorf("invalid host %q", host)
	}
	return nil
}

// safeArchivePath rejects absolute paths, parent traversal and Windows volume
// syntax. It returns the cleaned slash-relative path.
func safeArchivePath(name string) (string, error) {
	name = strings.TrimSpace(strings.ReplaceAll(name, `\`, "/"))
	if name == "" || name == "." {
		return "", nil
	}
	if strings.HasPrefix(name, "/") || strings.Contains(name, ":") {
		return "", fmt.Errorf("plugin package path %q is absolute", name)
	}
	cleaned := filepath.ToSlash(filepath.Clean(name))
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("plugin package path %q leaves the package", name)
	}
	return cleaned, nil
}

func extractFile(file *zip.File, target string) (int64, error) {
	stream, err := file.Open()
	if err != nil {
		return 0, err
	}
	defer stream.Close()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	// Read one byte beyond the limit so a decompression expansion is detected,
	// then require the actual length to match the declared one.
	written, copyErr := io.Copy(out, io.LimitReader(stream, MaxFileBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return written, copyErr
	}
	if closeErr != nil {
		return written, closeErr
	}
	if written > MaxFileBytes {
		return written, fmt.Errorf("plugin package entry %q is too large", file.Name)
	}
	if uint64(written) != file.UncompressedSize64 {
		return written, fmt.Errorf("plugin package entry %q declares %d bytes but expands to %d",
			file.Name, file.UncompressedSize64, written)
	}
	return written, nil
}

func hashFile(path string) (string, error) {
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
// install time. The runner calls it before every start.
func VerifyExecutable(path, expected string) error {
	actual, err := hashFile(path)
	if err != nil {
		return err
	}
	if expected == "" || actual != expected {
		return errors.New("plugin executable hash changed since install")
	}
	return nil
}
