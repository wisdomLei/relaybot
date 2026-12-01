package pluginhost

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"relaybot/internal/domain"
)

var (
	ErrPluginNotFound = errors.New("插件未安装")
	ErrNoBuiltin      = errors.New("插件没有可还原的内置版本")
	ErrRolledBack     = errors.New("插件更新失败，已回滚到上一版本")
)

type InstallKind string

const (
	InstallKindZip InstallKind = "zip"
	InstallKindExe InstallKind = "exe"

	// MaxPluginUploadBytes is the HTTP request-body limit for plugin uploads.
	MaxPluginUploadBytes = maxUploadBytes
)

type InstallResult struct {
	PluginID   string
	Action     string
	Version    string
	SHA256     string
	Restarted  bool
	RolledBack bool
}

// RollbackError reports that the new version failed and the previous files
// were restored. Cause is the start failure; Restore is non-nil when even the
// old version failed to restart.
type RollbackError struct {
	Cause   error
	Restore error
}

func (e *RollbackError) Error() string {
	if e.Restore != nil {
		return fmt.Sprintf("%s；恢复旧版本时也失败：%v", e.Cause, e.Restore)
	}
	return fmt.Sprintf("%s（已回滚到上一版本）", e.Cause)
}

func (e *RollbackError) Unwrap() error { return e.Cause }

// InstallZip installs a new plugin or updates an existing one. An empty
// expectID means the manifest decides the ID; otherwise it must match.
func (s *Supervisor) InstallZip(ctx context.Context, expectID string, source io.Reader, size int64) (InstallResult, error) {
	if expectID != "" && !domain.ValidPluginID(expectID) {
		return InstallResult{}, errors.New("插件 ID 无效")
	}
	if strings.TrimSpace(s.cfg.PluginsDir) == "" {
		return InstallResult{}, errors.New("插件数据目录不可用")
	}
	spooled, cleanup, err := s.spoolUpload(source, size)
	if err != nil {
		return InstallResult{}, err
	}
	defer cleanup()

	archive, err := zip.OpenReader(spooled)
	if err != nil {
		return InstallResult{}, errors.New("无法读取 zip 包")
	}
	defer archive.Close()

	stage, err := s.newStagingDir()
	if err != nil {
		return InstallResult{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	prepared, err := extractBundle(stage, &archive.Reader, expectID)
	if err != nil {
		return InstallResult{}, err
	}
	id := prepared.manifest.ID

	s.installMu.Lock()
	defer s.installMu.Unlock()

	existing, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return InstallResult{}, err
	}
	if !found {
		plugins, err := s.store.ListPlugins(ctx)
		if err != nil {
			return InstallResult{}, err
		}
		if len(plugins) >= s.cfg.HardMaxPlugins {
			return InstallResult{}, fmt.Errorf("插件数量已达上限（%d）", s.cfg.HardMaxPlugins)
		}
	}
	if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
		return InstallResult{}, fmt.Errorf("插件 %s 正连接到开发桥，请先停止 devhost", id)
	}

	_, builtin := s.builtinCandidate(id)
	if err := validateSystemManifest(existing, found, builtin, prepared.manifest); err != nil {
		return InstallResult{}, err
	}
	inst := s.installInstance(id, existing, found)
	inst.opMu.Lock()
	defer inst.opMu.Unlock()
	result, err := s.commitStaged(ctx, id, stage, prepared.kind, prepared.manifest, existing, found, builtin, inst)
	if err == nil {
		stage = ""
	}
	return result, err
}

// ReplaceExecutable replaces only the executable of an installed plugin.
func (s *Supervisor) ReplaceExecutable(ctx context.Context, id string, source io.Reader, size int64) (InstallResult, error) {
	if !domain.ValidPluginID(id) {
		return InstallResult{}, errors.New("插件 ID 无效")
	}
	if strings.TrimSpace(s.cfg.PluginsDir) == "" {
		return InstallResult{}, errors.New("插件数据目录不可用")
	}
	existing, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return InstallResult{}, err
	}
	if !found {
		return InstallResult{}, ErrPluginNotFound
	}
	if strings.TrimSpace(existing.InstallDir) == "" {
		return InstallResult{}, errors.New("插件安装目录不可用")
	}
	if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
		return InstallResult{}, fmt.Errorf("插件 %s 正连接到开发桥，请先停止 devhost", id)
	}

	spooled, cleanup, err := s.spoolUpload(source, size)
	if err != nil {
		return InstallResult{}, err
	}
	defer cleanup()
	upload, err := os.Open(spooled)
	if err != nil {
		return InstallResult{}, err
	}
	defer upload.Close()

	stage, err := s.newStagingDir()
	if err != nil {
		return InstallResult{}, err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	prepared, err := stageFromExecutable(stage, existing.InstallDir, upload, size)
	if err != nil {
		return InstallResult{}, err
	}
	if prepared.manifest.ID != id {
		return InstallResult{}, fmt.Errorf("插件清单 ID 为 %q，与目标 %q 不一致", prepared.manifest.ID, id)
	}

	s.installMu.Lock()
	defer s.installMu.Unlock()
	_, builtin := s.builtinCandidate(id)
	if err := validateSystemManifest(existing, true, builtin, prepared.manifest); err != nil {
		return InstallResult{}, err
	}
	inst, unlock := s.lockInstance(existing)
	defer unlock()
	result, err := s.commitStaged(ctx, id, stage, prepared.kind, prepared.manifest, existing, true, builtin, inst)
	if err == nil {
		stage = ""
	}
	return result, err
}

// ResetToBuiltin removes the uploaded overlay and restarts the packaged copy.
func (s *Supervisor) ResetToBuiltin(ctx context.Context, id string) (InstallResult, error) {
	if !domain.ValidPluginID(id) {
		return InstallResult{}, errors.New("插件 ID 无效")
	}
	if strings.TrimSpace(s.cfg.PluginsDir) == "" {
		return InstallResult{}, errors.New("插件数据目录不可用")
	}
	existing, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return InstallResult{}, err
	}
	if !found {
		return InstallResult{}, ErrPluginNotFound
	}
	if existing.System {
		return InstallResult{}, errors.New("系统级插件不能还原为内置版本")
	}
	builtin, ok := s.builtinCandidate(id)
	if !ok {
		return InstallResult{}, ErrNoBuiltin
	}
	oldPointer, hadPointer, err := s.readPointer(id)
	if err != nil {
		return InstallResult{}, err
	}
	if !hadPointer {
		return InstallResult{}, errors.New("插件没有上传覆盖")
	}
	if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
		return InstallResult{}, fmt.Errorf("插件 %s 正连接到开发桥，请先停止 devhost", id)
	}

	s.installMu.Lock()
	defer s.installMu.Unlock()
	inst, unlock := s.lockInstance(existing)
	defer unlock()
	if err := s.stopForUpdate(ctx, inst); err != nil {
		return InstallResult{}, err
	}
	oldRecord := existing
	if err := s.removePointer(id); err != nil {
		return InstallResult{}, err
	}
	record := s.recordFromCandidate(oldRecord, builtin, true, true)
	record.Enabled = oldRecord.Enabled
	record.DescriptorJSON = ""
	record.Status = "stopped"
	record.LastError = ""
	if err := s.store.UpsertPlugin(ctx, record); err != nil {
		_ = s.writePointer(id, oldPointer)
		return InstallResult{}, err
	}
	if record.Enabled {
		if err := s.startPluginLocked(ctx, inst); err != nil {
			_ = s.writePointer(id, oldPointer)
			_ = s.store.UpsertPlugin(ctx, oldRecord)
			restoreErr := s.startPluginLocked(ctx, inst)
			return InstallResult{}, &RollbackError{Cause: err, Restore: restoreErr}
		}
	}
	s.pruneVersions(id, "", "")
	return InstallResult{
		PluginID: id, Action: "reset", Version: builtin.Manifest.Version,
		SHA256: builtin.SHA256, Restarted: record.Enabled,
	}, nil
}

func (s *Supervisor) installInstance(id string, existing domain.Plugin, found bool) *instance {
	if found {
		return s.instance(existing)
	}
	return s.instance(domain.Plugin{ID: id, Concurrency: s.cfg.DefaultConcurrency})
}

// commitStaged moves a validated bundle into the overlay, updates the record
// and restarts the plugin when it was enabled. The caller holds installMu and
// inst.opMu.
func (s *Supervisor) commitStaged(ctx context.Context, id, stage, kind string, expected domain.PluginManifest, existing domain.Plugin, found, builtin bool, inst *instance) (InstallResult, error) {
	token, err := newInstallToken()
	if err != nil {
		return InstallResult{}, err
	}
	versions := s.overrideVersionsDir(id)
	if err := os.MkdirAll(versions, 0o700); err != nil {
		return InstallResult{}, err
	}
	versionDir, err := s.versionDir(id, token)
	if err != nil {
		return InstallResult{}, err
	}
	if _, err := os.Stat(versionDir); err == nil {
		return InstallResult{}, errors.New("插件版本目录已存在，请重试")
	}
	if err := os.Rename(stage, versionDir); err != nil {
		return InstallResult{}, fmt.Errorf("保存插件版本失败：%w", err)
	}
	candidate, err := loadCandidate(versionDir, builtin)
	if err != nil {
		_ = os.RemoveAll(versionDir)
		return InstallResult{}, err
	}
	if candidate.ID != id || candidate.Manifest.Version != expected.Version {
		_ = os.RemoveAll(versionDir)
		return InstallResult{}, errors.New("插件清单在保存后发生变化")
	}

	oldPointer, hadPointer, err := s.readPointer(id)
	if err != nil {
		_ = os.RemoveAll(versionDir)
		return InstallResult{}, err
	}
	record := s.recordFromCandidate(existing, candidate, builtin, found)
	if !found {
		record.Enabled = record.System
		record.SortOrder = s.nextSortOrder(ctx)
	}
	record.DescriptorJSON = ""
	record.Status = "stopped"
	record.LastError = ""

	if err := s.stopForUpdate(ctx, inst); err != nil {
		_ = os.RemoveAll(versionDir)
		return InstallResult{}, err
	}
	pointer := installPointer{
		Version: token, Kind: kind, SHA256: candidate.SHA256,
		UploadedAt: time.Now().UTC(), BaseBuiltin: builtin,
	}
	if hadPointer {
		pointer.Previous = oldPointer.Version
	}
	if err := s.writePointer(id, pointer); err != nil {
		_ = os.RemoveAll(versionDir)
		return InstallResult{}, err
	}
	if err := s.store.UpsertPlugin(ctx, record); err != nil {
		if hadPointer {
			_ = s.writePointer(id, oldPointer)
		} else {
			_ = s.removePointer(id)
		}
		_ = os.RemoveAll(versionDir)
		return InstallResult{}, err
	}

	if record.Enabled {
		if err := s.startPluginLocked(ctx, inst); err != nil {
			return s.rollbackUpdate(ctx, id, inst, oldPointer, hadPointer, existing, found, token, err)
		}
	}
	s.pruneVersions(id, token, pointer.Previous)
	action := "updated"
	if !found {
		action = "installed"
	}
	return InstallResult{
		PluginID: id, Action: action, Version: candidate.Manifest.Version,
		SHA256: candidate.SHA256, Restarted: record.Enabled,
	}, nil
}

func (s *Supervisor) rollbackUpdate(ctx context.Context, id string, inst *instance, oldPointer installPointer, hadPointer bool, oldRecord domain.Plugin, found bool, failedToken string, cause error) (InstallResult, error) {
	s.stopInstance(ctx, inst, true)
	restoreErr := error(nil)
	if hadPointer {
		if err := s.writePointer(id, oldPointer); err != nil {
			restoreErr = err
		}
	} else if err := s.removePointer(id); err != nil {
		restoreErr = err
	}
	if found {
		if err := s.store.UpsertPlugin(ctx, oldRecord); err != nil && restoreErr == nil {
			restoreErr = err
		}
	} else if err := s.store.DeletePlugin(ctx, id); err != nil && restoreErr == nil {
		restoreErr = err
	}
	if failedDir, err := s.versionDir(id, failedToken); err == nil {
		_ = os.RemoveAll(failedDir)
	}
	if found && oldRecord.Enabled {
		restartCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		if err := s.startPluginLocked(restartCtx, inst); err != nil && restoreErr == nil {
			restoreErr = err
		}
		cancel()
	}
	if found {
		s.pruneVersions(id, oldPointer.Version, oldPointer.Previous)
	} else {
		s.pruneVersions(id)
	}
	return InstallResult{PluginID: id, RolledBack: true}, &RollbackError{Cause: cause, Restore: restoreErr}
}

func validateSystemManifest(existing domain.Plugin, found, builtin bool, manifest domain.PluginManifest) error {
	if found && existing.System && !manifest.System {
		return errors.New("系统级插件的更新包必须保留 \"system\": true")
	}
	if !found && manifest.System && !builtin {
		return errors.New("系统级插件只能由内置插件目录提供")
	}
	return nil
}

func (s *Supervisor) recordFromCandidate(existing domain.Plugin, candidate pluginCandidate, builtin, found bool) domain.Plugin {
	record := domain.Plugin{
		ID: candidate.ID, Name: candidate.Manifest.Name,
		Description: candidate.Manifest.Description, Author: candidate.Manifest.Author,
		Version: candidate.Manifest.Version, InstallDir: candidate.Dir,
		Executable: candidate.Executable, SHA256: candidate.SHA256,
		ManifestJSON: string(candidate.ManifestJSON), Builtin: builtin,
		// A plugin becomes system only when it is first registered from the
		// builtin directory; uploaded overrides must keep the flag.
		System:  existing.System || (!found && builtin && candidate.Manifest.System),
		Enabled: existing.Enabled, SortOrder: existing.SortOrder,
		TimeoutSeconds: existing.TimeoutSeconds, Concurrency: existing.Concurrency,
		CreatedAt: existing.CreatedAt, Status: "stopped",
	}
	if record.TimeoutSeconds <= 0 {
		record.TimeoutSeconds = s.cfg.DefaultTimeout
	}
	if record.Concurrency <= 0 {
		record.Concurrency = s.cfg.DefaultConcurrency
	}
	if record.System {
		record.Enabled = true
	}
	return record
}

func (s *Supervisor) nextSortOrder(ctx context.Context) int {
	plugins, err := s.store.ListPlugins(ctx)
	if err != nil {
		return 0
	}
	max := 0
	for _, record := range plugins {
		if record.SortOrder > max {
			max = record.SortOrder
		}
	}
	return max + 10
}

func (s *Supervisor) stopForUpdate(ctx context.Context, inst *instance) error {
	inst.mu.Lock()
	client := inst.client
	inst.mu.Unlock()
	s.stopInstance(ctx, inst, true)
	if client == nil {
		return nil
	}
	deadline := time.Now().Add(5 * time.Second)
	for !client.Exited() && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if !client.Exited() {
		return errors.New("插件进程未能退出，请稍后重试")
	}
	return nil
}

func (s *Supervisor) newStagingDir() (string, error) {
	tmp := filepath.Join(s.cfg.PluginsDir, ".tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(tmp, "stage-*")
	if err != nil {
		return "", err
	}
	return dir, nil
}

func (s *Supervisor) spoolUpload(source io.Reader, size int64) (string, func(), error) {
	if size > maxUploadBytes {
		return "", nil, fmt.Errorf("上传文件过大（最多 %d MiB）", maxUploadBytes>>20)
	}
	tmp := filepath.Join(s.cfg.PluginsDir, ".tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return "", nil, err
	}
	file, err := os.CreateTemp(tmp, "upload-*")
	if err != nil {
		return "", nil, err
	}
	name := file.Name()
	cleanup := func() { _ = os.Remove(name) }
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		cleanup()
		return "", nil, err
	}
	written, copyErr := io.Copy(file, io.LimitReader(source, maxUploadBytes+1))
	closeErr := file.Close()
	if copyErr != nil {
		cleanup()
		return "", nil, copyErr
	}
	if closeErr != nil {
		cleanup()
		return "", nil, closeErr
	}
	if written > maxUploadBytes {
		cleanup()
		return "", nil, fmt.Errorf("上传文件过大（最多 %d MiB）", maxUploadBytes>>20)
	}
	if written == 0 {
		cleanup()
		return "", nil, errors.New("上传文件为空")
	}
	return name, cleanup, nil
}

func newInstallToken() (string, error) {
	random := make([]byte, 4)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return time.Now().UTC().Format("20060102T150405") + "-" + hex.EncodeToString(random), nil
}

// pruneVersions removes overlay versions other than the ones still referenced.
func (s *Supervisor) pruneVersions(id string, keep ...string) {
	keepSet := make(map[string]bool, len(keep))
	for _, token := range keep {
		if token != "" {
			keepSet[token] = true
		}
	}
	entries, err := os.ReadDir(s.overrideVersionsDir(id))
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || keepSet[entry.Name()] {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		_ = os.RemoveAll(filepath.Join(s.overrideVersionsDir(id), name))
	}
}
