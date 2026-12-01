package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"relaybot/internal/domain"
)

// The overlay is a data-directory layer that survives host package upgrades.
// Each uploaded plugin version is immutable; "current" is a small JSON pointer
// file switched atomically so a crash never leaves a half-installed plugin.
type installPointer struct {
	Version     string    `json:"version"`
	Previous    string    `json:"previous,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	UploadedAt  time.Time `json:"uploaded_at,omitempty"`
	BaseBuiltin bool      `json:"base_builtin,omitempty"`
}

type pluginCandidate struct {
	ID           string
	Dir          string
	Executable   string
	SHA256       string
	ManifestJSON []byte
	Manifest     domain.PluginManifest
	Builtin      bool
}

// InstallState describes where a plugin's files currently come from.
type InstallState struct {
	PluginID    string
	Source      string // "builtin", "uploaded", or "" when files are missing
	InstallKind string
	UploadedAt  time.Time
	Overridden  bool
	HasBuiltin  bool
	BuiltinDir  string
}

func (s *Supervisor) pluginRoot(id string) string {
	return filepath.Join(s.cfg.PluginsDir, id)
}

func (s *Supervisor) overrideRoot(id string) string {
	return filepath.Join(s.pluginRoot(id), "override")
}

func (s *Supervisor) overrideVersionsDir(id string) string {
	return filepath.Join(s.overrideRoot(id), "versions")
}

func (s *Supervisor) overridePointerPath(id string) string {
	return filepath.Join(s.overrideRoot(id), "current")
}

func validVersionToken(token string) bool {
	if len(token) == 0 || len(token) > 64 {
		return false
	}
	for i := 0; i < len(token); i++ {
		character := token[i]
		if character != '_' && character != '-' && character != '.' &&
			(character < 'a' || character > 'z') &&
			(character < 'A' || character > 'Z') &&
			(character < '0' || character > '9') {
			return false
		}
	}
	return token != "." && token != ".."
}

func (s *Supervisor) versionDir(id, token string) (string, error) {
	if !validVersionToken(token) {
		return "", fmt.Errorf("invalid plugin version token %q", token)
	}
	root := s.overrideVersionsDir(id)
	dir := filepath.Join(root, token)
	relative, err := filepath.Rel(root, dir)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("plugin version escapes the overlay directory")
	}
	return dir, nil
}

func (s *Supervisor) readPointer(id string) (installPointer, bool, error) {
	if !domain.ValidPluginID(id) {
		return installPointer{}, false, errors.New("invalid plugin id")
	}
	raw, err := os.ReadFile(s.overridePointerPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return installPointer{}, false, nil
	}
	if err != nil {
		return installPointer{}, false, err
	}
	var pointer installPointer
	if err := json.Unmarshal(raw, &pointer); err != nil {
		return installPointer{}, false, fmt.Errorf("decode overlay pointer: %w", err)
	}
	if !validVersionToken(pointer.Version) {
		return installPointer{}, false, fmt.Errorf("invalid overlay version %q", pointer.Version)
	}
	if pointer.Previous != "" && !validVersionToken(pointer.Previous) {
		return installPointer{}, false, fmt.Errorf("invalid previous overlay version %q", pointer.Previous)
	}
	return pointer, true, nil
}

func (s *Supervisor) writePointer(id string, pointer installPointer) error {
	if !domain.ValidPluginID(id) {
		return errors.New("invalid plugin id")
	}
	if !validVersionToken(pointer.Version) {
		return fmt.Errorf("invalid overlay version %q", pointer.Version)
	}
	if pointer.Previous != "" && !validVersionToken(pointer.Previous) {
		return fmt.Errorf("invalid previous overlay version %q", pointer.Previous)
	}
	root := s.overrideRoot(id)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(pointer, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	temp, err := os.CreateTemp(root, "current.tmp-*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if _, err := temp.Write(raw); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, s.overridePointerPath(id))
}

func (s *Supervisor) removePointer(id string) error {
	err := os.Remove(s.overridePointerPath(id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// loadCandidate reads and validates one plugin directory.
func loadCandidate(dir string, builtin bool) (pluginCandidate, error) {
	manifestPath := filepath.Join(dir, "plugin.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return pluginCandidate{}, fmt.Errorf("read plugin manifest: %w", err)
	}
	var manifest domain.PluginManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return pluginCandidate{}, fmt.Errorf("decode plugin manifest: %w", err)
	}
	if !domain.ValidPluginID(manifest.ID) {
		return pluginCandidate{}, fmt.Errorf("invalid plugin id %q", manifest.ID)
	}
	if err := validateConsoleManifest(manifest); err != nil {
		return pluginCandidate{}, fmt.Errorf("invalid plugin console: %w", err)
	}
	if err := validateToolGroups(manifest); err != nil {
		return pluginCandidate{}, fmt.Errorf("invalid plugin tool_groups: %w", err)
	}
	executable, err := resolveExecutablePath(dir, manifest.Executable)
	if err != nil {
		return pluginCandidate{}, err
	}
	info, err := os.Stat(executable)
	if err != nil {
		return pluginCandidate{}, fmt.Errorf("plugin executable: %w", err)
	}
	if !info.Mode().IsRegular() {
		return pluginCandidate{}, errors.New("plugin executable is not a regular file")
	}
	hash, err := fileSHA256(executable)
	if err != nil {
		return pluginCandidate{}, err
	}
	return pluginCandidate{
		ID: manifest.ID, Dir: dir, Executable: executable, SHA256: hash,
		ManifestJSON: raw, Manifest: manifest, Builtin: builtin,
	}, nil
}

func (s *Supervisor) builtinCandidate(id string) (pluginCandidate, bool) {
	if !domain.ValidPluginID(id) || strings.TrimSpace(s.cfg.BuiltinPluginsDir) == "" {
		return pluginCandidate{}, false
	}
	candidate, err := loadCandidate(filepath.Join(s.cfg.BuiltinPluginsDir, id), true)
	if err != nil || candidate.ID != id {
		return pluginCandidate{}, false
	}
	return candidate, true
}

func (s *Supervisor) overrideCandidate(id string) (pluginCandidate, installPointer, bool, error) {
	pointer, ok, err := s.readPointer(id)
	if err != nil || !ok {
		return pluginCandidate{}, pointer, false, err
	}
	dir, err := s.versionDir(id, pointer.Version)
	if err != nil {
		return pluginCandidate{}, pointer, false, err
	}
	candidate, err := loadCandidate(dir, false)
	if err != nil {
		return pluginCandidate{}, pointer, false, err
	}
	if candidate.ID != id {
		return pluginCandidate{}, pointer, false, fmt.Errorf("overlay manifest id %q does not match %q", candidate.ID, id)
	}
	if pointer.SHA256 != "" && !strings.EqualFold(pointer.SHA256, candidate.SHA256) {
		return pluginCandidate{}, pointer, false, fmt.Errorf("overlay executable hash changed: expected %s, got %s", pointer.SHA256, candidate.SHA256)
	}
	return candidate, pointer, true, nil
}

func (s *Supervisor) scanBuiltinCandidates() map[string]pluginCandidate {
	result := make(map[string]pluginCandidate)
	if strings.TrimSpace(s.cfg.BuiltinPluginsDir) == "" {
		return result
	}
	entries, err := os.ReadDir(s.cfg.BuiltinPluginsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.logger.Warn("scan builtin plugins", "error", err)
		}
		return result
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(s.cfg.BuiltinPluginsDir, entry.Name())
		candidate, err := loadCandidate(dir, true)
		if err != nil {
			// A directory without plugin.json is simply not a plugin.
			if !errors.Is(err, os.ErrNotExist) {
				s.logger.Warn("invalid builtin plugin manifest", "path", dir, "error", err)
			}
			continue
		}
		if existing, found := result[candidate.ID]; found {
			s.logger.Warn("duplicate builtin plugin id", "plugin_id", candidate.ID,
				"kept", existing.Dir, "ignored", dir)
			continue
		}
		result[candidate.ID] = candidate
	}
	return result
}

func (s *Supervisor) scanOverrideCandidates(builtins map[string]pluginCandidate) map[string]pluginCandidate {
	result := make(map[string]pluginCandidate)
	if strings.TrimSpace(s.cfg.PluginsDir) == "" {
		return result
	}
	entries, err := os.ReadDir(s.cfg.PluginsDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			s.logger.Warn("scan plugin overlays", "error", err)
		}
		return result
	}
	for _, entry := range entries {
		if !entry.IsDir() || !domain.ValidPluginID(entry.Name()) {
			continue
		}
		id := entry.Name()
		candidate, _, ok, err := s.overrideCandidate(id)
		if err != nil {
			s.logger.Warn("invalid plugin overlay", "plugin_id", id, "error", err)
			continue
		}
		if !ok {
			continue
		}
		_, isBuiltin := builtins[id]
		candidate.Builtin = isBuiltin
		result[id] = candidate
	}
	return result
}

// InstallState reports the effective file source for the admin panel.
func (s *Supervisor) InstallState(id string) InstallState {
	state := InstallState{PluginID: id}
	if !domain.ValidPluginID(id) {
		return state
	}
	builtin, hasBuiltin := s.builtinCandidate(id)
	state.HasBuiltin = hasBuiltin
	if hasBuiltin {
		state.BuiltinDir = builtin.Dir
	}
	if _, pointer, ok, err := s.overrideCandidate(id); err == nil && ok {
		state.Source = "uploaded"
		state.InstallKind = pointer.Kind
		state.UploadedAt = pointer.UploadedAt
		if state.UploadedAt.IsZero() {
			if info, statErr := os.Stat(s.overridePointerPath(id)); statErr == nil {
				state.UploadedAt = info.ModTime()
			}
		}
		state.Overridden = hasBuiltin
		return state
	}
	if hasBuiltin {
		state.Source = "builtin"
	}
	return state
}

// InstallBuiltins reconciles the builtin and uploaded plugins into the store.
// Existing enable/disable choices and panel keywords are preserved.
func (s *Supervisor) InstallBuiltins(ctx context.Context) error {
	return s.ReconcileInstalls(ctx)
}

// ReconcileInstalls upserts each plugin exactly once per boot. Uploaded
// versions under the data directory take precedence over packaged builtins.
func (s *Supervisor) ReconcileInstalls(ctx context.Context) error {
	builtins := s.scanBuiltinCandidates()
	overrides := s.scanOverrideCandidates(builtins)

	effective := make(map[string]pluginCandidate, len(builtins)+len(overrides))
	for id, candidate := range builtins {
		effective[id] = candidate
	}
	for id, candidate := range overrides {
		effective[id] = candidate
	}
	ids := make([]string, 0, len(effective))
	for id := range effective {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	existingList, err := s.store.ListPlugins(ctx)
	if err != nil {
		return err
	}
	existingByID := make(map[string]domain.Plugin, len(existingList))
	maxSort := 0
	for _, record := range existingList {
		existingByID[record.ID] = record
		if record.SortOrder > maxSort {
			maxSort = record.SortOrder
		}
	}

	for _, id := range ids {
		candidate := effective[id]
		existing, found := existingByID[id]
		record := domain.Plugin{
			ID: candidate.ID, Name: candidate.Manifest.Name,
			Description: candidate.Manifest.Description, Author: candidate.Manifest.Author,
			Version: candidate.Manifest.Version, InstallDir: candidate.Dir,
			Executable: candidate.Executable, SHA256: candidate.SHA256,
			ManifestJSON:   string(candidate.ManifestJSON),
			Builtin:        candidate.Builtin,
			System:         existing.System || (candidate.Builtin && candidate.Manifest.System),
			Enabled:        false,
			TimeoutSeconds: s.cfg.DefaultTimeout, Concurrency: s.cfg.DefaultConcurrency,
			Status: "stopped",
		}
		if !found && record.System {
			// System plugins are required to run; only their per-group policy
			// can switch them off for a conversation.
			record.Enabled = true
		}
		if found {
			record.Enabled = existing.Enabled
			record.SortOrder = existing.SortOrder
			record.TimeoutSeconds = existing.TimeoutSeconds
			record.Concurrency = existing.Concurrency
			record.Status = existing.Status
			record.DescriptorJSON = existing.DescriptorJSON
			if existing.Version == record.Version && strings.EqualFold(existing.SHA256, record.SHA256) {
				record.CreatedAt = existing.CreatedAt
			}
			// Files are back on disk; the missing marker must not outlive them.
			if record.Status == "missing" {
				record.Status = "stopped"
			}
		} else if !candidate.Builtin {
			record.SortOrder = maxSort + 10
		}
		if record.System {
			// A legacy row may still say disabled; the global switch of a system
			// plugin is not user-controlled, only its per-group policy is.
			record.Enabled = true
		}
		if err := s.store.UpsertPlugin(ctx, record); err != nil {
			return err
		}
		keywords, err := s.store.PluginKeywords(ctx, candidate.ID)
		if err != nil {
			return err
		}
		if len(keywords) == 0 {
			seeds := make([]domain.KeywordSpec, 0, len(candidate.Manifest.Keywords))
			for _, keyword := range candidate.Manifest.Keywords {
				if strings.TrimSpace(keyword.Keyword) == "" {
					continue
				}
				seeds = append(seeds, domain.KeywordSpec{
					Keyword: keyword.Keyword,
					Alias:   strings.Join(keyword.Aliases, ","),
				})
			}
			if len(seeds) > 0 {
				if err := s.store.ReplacePluginKeywords(ctx, candidate.ID, seeds); err != nil {
					return err
				}
			}
		}
	}

	for _, record := range existingList {
		if _, found := effective[record.ID]; found {
			continue
		}
		if record.Status == "missing" && record.LastError == missingPluginError {
			continue
		}
		_ = s.store.UpdatePluginStatus(ctx, record.ID, "missing", missingPluginError)
		s.logger.Warn("plugin files are missing", "plugin_id", record.ID, "install_dir", record.InstallDir)
	}

	s.cleanupStaging()
	return nil
}

const missingPluginError = "插件文件已丢失"

// cleanupStaging removes stale extraction and upload spool directories.
func (s *Supervisor) cleanupStaging() {
	if strings.TrimSpace(s.cfg.PluginsDir) == "" {
		return
	}
	cutoff := time.Now().Add(-time.Hour)
	entries, err := os.ReadDir(s.cfg.PluginsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !domain.ValidPluginID(entry.Name()) {
			continue
		}
		pluginRoot := filepath.Join(s.cfg.PluginsDir, entry.Name())
		staged, err := os.ReadDir(pluginRoot)
		if err != nil {
			continue
		}
		for _, item := range staged {
			if !item.IsDir() || !strings.HasPrefix(item.Name(), "stage-") {
				continue
			}
			path := filepath.Join(pluginRoot, item.Name())
			if info, err := item.Info(); err == nil && info.ModTime().Before(cutoff) {
				_ = os.RemoveAll(path)
			}
		}
	}
	tmpDir := filepath.Join(s.cfg.PluginsDir, ".tmp")
	entries, err = os.ReadDir(tmpDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, "upload-") && !strings.HasPrefix(name, "stage-") {
			continue
		}
		path := filepath.Join(tmpDir, name)
		info, err := entry.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if entry.IsDir() {
			_ = os.RemoveAll(path)
		} else {
			_ = os.Remove(path)
		}
	}
}
