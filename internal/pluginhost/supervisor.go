// Package plugins supervises plugin child processes. Every enabled plugin runs
// in its own process inside the platform sandbox (a Job Object on Windows, a
// process group on Unix); a crash, timeout, reload or capability failure never
// takes down the host or the other plugins.
package pluginhost

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"relaybot/internal/channelops"
	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/process"
	"relaybot/internal/router"
	"relaybot/internal/store"
)

const (
	failureWindow = 10 * time.Minute
	maxFailures   = 5
	aiTimeout     = 60 * time.Second
)

type Supervisor struct {
	cfg     config.Config
	store   *store.Store
	ops     channelops.Backend
	runtime Runtime
	logger  *slog.Logger

	mu        sync.Mutex
	installMu sync.Mutex
	instances map[string]*instance
	capOwners map[string][]string
	quotes    *channelops.QuoteGate
	remote    RemoteRunner
	closed    bool
}

type instance struct {
	plugin domain.Plugin

	opMu     sync.Mutex
	mu       sync.Mutex
	client   Client
	sem      chan struct{}
	failures []time.Time
	restart  bool
	running  bool
	// active counts in-flight capability/command calls. Idle shutdown is only
	// armed when the process is running and nothing is using it.
	active         int
	idleTimer      *time.Timer
	idleGeneration uint64
}

func New(cfg config.Config, st *store.Store, ops channelops.Backend, runtime Runtime, logger *slog.Logger) *Supervisor {
	if logger == nil {
		logger = slog.Default()
	}
	return &Supervisor{
		cfg: cfg, store: st, ops: ops, runtime: runtime,
		logger:    logger.With("component", "plugins"),
		instances: make(map[string]*instance),
		capOwners: make(map[string][]string),
		quotes:    channelops.NewQuoteGate(),
	}
}

// StartAll starts every enabled plugin. Failures are recorded per plugin and do
// not abort host startup.
func (s *Supervisor) StartAll(ctx context.Context) {
	plugins, err := s.store.ListEnabledPlugins(ctx)
	if err != nil {
		s.logger.Error("list enabled plugins", "error", err)
		return
	}
	for _, record := range plugins {
		if err := s.StartPlugin(ctx, record.ID); err != nil {
			s.logger.Error("plugin start failed", "plugin_id", record.ID, "error", err)
			_ = s.store.UpdatePluginStatus(ctx, record.ID, "error", publicError(err))
		}
	}
}

// lockInstance returns the instance for a record and holds its operation lock.
// All stop/swap/start sequences for one plugin must hold this lock.
func (s *Supervisor) lockInstance(record domain.Plugin) (*instance, func()) {
	inst := s.instance(record)
	inst.opMu.Lock()
	return inst, inst.opMu.Unlock
}

func (s *Supervisor) StartPlugin(ctx context.Context, id string) error {
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("plugin %s is not installed", id)
	}
	inst, unlock := s.lockInstance(record)
	defer unlock()
	return s.startPluginLocked(ctx, inst)
}

// startPluginLocked starts an enabled plugin. The caller must hold inst.opMu.
func (s *Supervisor) startPluginLocked(ctx context.Context, inst *instance) error {
	inst.mu.Lock()
	id := inst.plugin.ID
	inst.mu.Unlock()
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("plugin %s is not installed", id)
	}
	inst.mu.Lock()
	inst.plugin = record
	inst.mu.Unlock()
	if !record.Enabled {
		return nil
	}
	if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
		return fmt.Errorf("plugin %s is attached to a development host; stop the dev host before starting it locally", id)
	}
	return s.startInstance(ctx, inst)
}

func (s *Supervisor) StopPlugin(ctx context.Context, id string) error {
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	inst, unlock := s.lockInstance(record)
	defer unlock()
	s.stopInstance(ctx, inst, true)
	_ = s.store.UpdatePluginStatus(ctx, id, "stopped", "")
	return nil
}

func (s *Supervisor) Reload(ctx context.Context, id string) error {
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("plugin %s is not installed", id)
	}
	inst, unlock := s.lockInstance(record)
	defer unlock()
	s.stopInstance(ctx, inst, true)
	return s.startPluginLocked(ctx, inst)
}

// Uninstall removes an uploaded, non-system plugin: the process is stopped,
// its registration and policies are deleted, and the uploaded files are
// removed. Its private data directory (data/plugins/<id>/data) is kept so a
// later reinstall does not silently destroy user data.
func (s *Supervisor) Uninstall(ctx context.Context, id string) error {
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return ErrPluginNotFound
	}
	if record.System {
		return errors.New("系统级插件不能卸载")
	}
	if record.Builtin {
		return errors.New("内置插件不能卸载，可停用或还原内置版本")
	}
	if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
		return fmt.Errorf("插件 %s 正连接到开发桥，请先停止 devhost", id)
	}
	inst, unlock := s.lockInstance(record)
	defer unlock()
	s.stopInstance(ctx, inst, true)
	if err := s.store.DeletePlugin(ctx, id); err != nil {
		return err
	}
	if err := os.RemoveAll(s.overrideRoot(id)); err != nil {
		s.logger.Warn("plugin files were not fully removed", "plugin_id", id, "error", err)
	}
	s.mu.Lock()
	delete(s.instances, id)
	s.mu.Unlock()
	return nil
}

func (s *Supervisor) SetEnabled(ctx context.Context, id string, enabled bool) error {
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("plugin %s is not installed", id)
	}
	if !enabled && record.System {
		return fmt.Errorf("插件 %s 是系统级插件，不能全局停用", id)
	}
	inst, unlock := s.lockInstance(record)
	defer unlock()
	if enabled {
		if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
			return fmt.Errorf("plugin %s is attached to a development host; stop the dev host before enabling it locally", id)
		}
	}
	if err := s.store.UpdatePluginEnabled(ctx, id, enabled); err != nil {
		return err
	}
	if !enabled {
		s.stopInstance(ctx, inst, true)
		_ = s.store.UpdatePluginStatus(ctx, id, "stopped", "")
		return nil
	}
	return s.startPluginLocked(ctx, inst)
}

func (s *Supervisor) UpdateSettings(ctx context.Context, id string, sortOrder, timeout, concurrency int, enabled bool) error {
	record, found, err := s.store.GetPlugin(ctx, id)
	if err != nil || !found {
		return err
	}
	if record.System && !enabled {
		return fmt.Errorf("插件 %s 是系统级插件，不能全局停用", id)
	}
	inst, unlock := s.lockInstance(record)
	defer unlock()
	if enabled && !record.Enabled {
		if remote := s.remoteRunner(); remote != nil && remote.Attached(id) {
			return fmt.Errorf("plugin %s is attached to a development host; stop the dev host before enabling it locally", id)
		}
	}
	if err := s.store.UpdatePluginSettings(ctx, id, sortOrder, timeout, concurrency, enabled); err != nil {
		return err
	}
	inst.mu.Lock()
	if capacity := normalizeConcurrency(concurrency); capacity != cap(inst.sem) {
		inst.sem = make(chan struct{}, capacity)
	}
	inst.plugin.SortOrder = sortOrder
	inst.plugin.TimeoutSeconds = timeout
	inst.plugin.Concurrency = concurrency
	inst.mu.Unlock()
	if record.Enabled && !enabled {
		s.stopInstance(ctx, inst, true)
		_ = s.store.UpdatePluginStatus(ctx, id, "stopped", "")
		return nil
	}
	if !record.Enabled && enabled {
		return s.startPluginLocked(ctx, inst)
	}
	return nil
}

// Call invokes one capability on a specific plugin.
func (s *Supervisor) Call(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	return s.callCapability(ctx, pluginID, request, true)
}

// CallAdmin invokes a plugin's control-panel capability. Admin failures are
// user-visible errors, not plugin health signals, so they never restart the
// plugin process.
func (s *Supervisor) CallAdmin(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	return s.callCapability(ctx, pluginID, request, false)
}

func (s *Supervisor) callCapability(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest, observe bool) (pluginabi.CapabilityResult, error) {
	if remote := s.remoteRunner(); remote != nil && remote.Attached(pluginID) {
		started := time.Now()
		result, err := remote.InvokeCapability(ctx, pluginID, request, s.remoteTimeout(ctx, pluginID, request))
		s.recordCall(ctx, pluginID, request.Name, "", "", err, started)
		return result, err
	}
	inst := s.lookup(pluginID)
	if inst == nil {
		return pluginabi.CapabilityResult{}, pluginabi.NewError(pluginabi.CategoryNotFound, "capability.call", "plugin is not running")
	}
	endCall := s.beginCall(inst)
	defer endCall()
	if err := s.ensureRunning(ctx, inst); err != nil {
		return pluginabi.CapabilityResult{}, err
	}
	timeout := s.timeoutForRequest(inst, request)
	client := s.currentClient(inst)
	if client == nil {
		return pluginabi.CapabilityResult{}, pluginabi.NewError(pluginabi.CategoryUnavailable, "capability.call", "plugin is not running")
	}
	inst.mu.Lock()
	sem := inst.sem
	inst.mu.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return pluginabi.CapabilityResult{}, pluginabi.NewError(pluginabi.CategoryCanceled, "capability.call", "call cancelled")
	}
	started := time.Now()
	callCtx, cancel := boundedContext(ctx, timeout)
	defer cancel()
	type outcome struct {
		result pluginabi.CapabilityResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := client.HandleCapability(callCtx, request)
		done <- outcome{result: result, err: err}
	}()
	select {
	case value := <-done:
		s.recordCall(ctx, pluginID, request.Name, "", "", value.err, started)
		if value.err != nil && observe {
			s.observeCallError(inst, value.err)
		}
		return value.result, value.err
	case <-callCtx.Done():
		s.recordCall(ctx, pluginID, request.Name, "", "", context.DeadlineExceeded, started)
		if observe {
			s.fail(inst, "plugin call timed out")
		}
		return pluginabi.CapabilityResult{}, pluginabi.NewError(pluginabi.CategoryDeadlineExceeded, "capability.call", "plugin call timed out")
	}
}

// CallFrom implements hostcap.CapabilityRouter: it resolves the capability
// name to the plugin that declared it. Keyword and admin capabilities are
// per-plugin routes, so several plugins may declare them; a cross-plugin call
// is only possible when exactly one provider exists.
func (s *Supervisor) CallFrom(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	s.mu.Lock()
	owners := append([]string(nil), s.capOwners[strings.ToLower(strings.TrimSpace(request.Name))]...)
	s.mu.Unlock()
	switch len(owners) {
	case 0:
		return pluginabi.CapabilityResult{}, pluginabi.NewError(pluginabi.CategoryNotFound, "capability.call", "capability is not registered")
	case 1:
	default:
		return pluginabi.CapabilityResult{}, pluginabi.NewError(pluginabi.CategoryFailedPrecondition, "capability.call", "capability is provided by multiple plugins")
	}
	_ = pluginID
	return s.Call(ctx, owners[0], request)
}

func (s *Supervisor) CallCommand(ctx context.Context, pluginID string, invocation pluginabi.Invocation) error {
	if remote := s.remoteRunner(); remote != nil && remote.Attached(pluginID) {
		started := time.Now()
		err := remote.InvokeCommand(ctx, pluginID, invocation, s.remoteTimeout(ctx, pluginID, pluginabi.CapabilityRequest{Name: "command"}))
		s.recordCall(ctx, pluginID, "command", "", "", err, started)
		return err
	}
	inst := s.lookup(pluginID)
	if inst == nil {
		return pluginabi.NewError(pluginabi.CategoryNotFound, "command.call", "plugin is not running")
	}
	endCall := s.beginCall(inst)
	defer endCall()
	if err := s.ensureRunning(ctx, inst); err != nil {
		return err
	}
	client := s.currentClient(inst)
	if client == nil {
		return pluginabi.NewError(pluginabi.CategoryUnavailable, "command.call", "plugin is not running")
	}
	inst.mu.Lock()
	sem := inst.sem
	timeout := inst.plugin.TimeoutSeconds
	inst.mu.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return pluginabi.NewError(pluginabi.CategoryCanceled, "command.call", "call cancelled")
	}
	started := time.Now()
	callCtx, cancel := boundedContext(ctx, timeoutFor(timeout))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.HandleCommand(callCtx, invocation) }()
	select {
	case err := <-done:
		s.recordCall(ctx, pluginID, "command", "", "", err, started)
		if err != nil {
			s.observeCallError(inst, err)
		}
		return err
	case <-callCtx.Done():
		s.recordCall(ctx, pluginID, "command", "", "", context.DeadlineExceeded, started)
		s.fail(inst, "plugin command timed out")
		return pluginabi.NewError(pluginabi.CategoryDeadlineExceeded, "command.call", "plugin command timed out")
	}
}

func (s *Supervisor) HasCapability(pluginID, name string) bool {
	record, found, err := s.store.GetPlugin(context.Background(), pluginID)
	if err != nil || !found || record.DescriptorJSON == "" {
		return false
	}
	return strings.Contains(strings.ToLower(record.DescriptorJSON), strings.ToLower(name))
}

func (s *Supervisor) Shutdown(ctx context.Context) {
	s.mu.Lock()
	s.closed = true
	instances := make([]*instance, 0, len(s.instances))
	for _, inst := range s.instances {
		instances = append(instances, inst)
	}
	s.mu.Unlock()
	for _, inst := range instances {
		s.stopInstance(ctx, inst, true)
	}
}

func (s *Supervisor) instance(record domain.Plugin) *instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	if inst, ok := s.instances[record.ID]; ok {
		return inst
	}
	inst := &instance{
		plugin: record,
		sem:    make(chan struct{}, normalizeConcurrency(record.Concurrency)),
	}
	s.instances[record.ID] = inst
	return inst
}

func (s *Supervisor) lookup(id string) *instance {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.instances[id]
}

func (s *Supervisor) currentClient(inst *instance) Client {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.client == nil || inst.client.Exited() {
		return nil
	}
	return inst.client
}

func (s *Supervisor) startInstance(ctx context.Context, inst *instance) error {
	inst.mu.Lock()
	if inst.running && inst.client != nil && !inst.client.Exited() {
		inst.mu.Unlock()
		return nil
	}
	record := inst.plugin
	inst.mu.Unlock()

	if err := os.MkdirAll(record.InstallDir, 0o700); err != nil {
		return err
	}
	hash, err := fileSHA256(record.Executable)
	if err != nil {
		return err
	}
	if record.SHA256 != "" && !strings.EqualFold(record.SHA256, hash) {
		return fmt.Errorf("plugin executable hash changed: expected %s, got %s", record.SHA256, hash)
	}
	dataRoot := filepath.Join(s.cfg.DataDir, "plugins", record.ID, "data")
	lockPath := filepath.Join(s.cfg.DataDir, "plugins", record.ID, "run", "plugin-"+record.ID+".lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(dataRoot, 0o700); err != nil {
		return err
	}
	configBytes, _, err := s.store.PluginConfig(ctx, record.ID)
	if err != nil {
		return err
	}
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	client, err := s.runtime.Start(startCtx, StartOptions{
		PluginID:     record.ID,
		Executable:   record.Executable,
		InstallDir:   record.InstallDir,
		DataRoot:     dataRoot,
		LockPath:     lockPath,
		MemoryLimit:  s.cfg.PluginMemoryLimit,
		Config:       configBytes,
		Env:          []string{"GOLEM_PLUGIN_LOCK_PATH=" + lockPath},
		StartTimeout: 15 * time.Second,
		Store:        s.store,
		Backend:      s.ops,
		Router:       s,
		Quotes:       s.quotes,
		Logger:       s.logger,
	})
	if err != nil {
		s.logger.Error("plugin process start failed", "plugin_id", record.ID, "error", err)
		return err
	}
	descriptor := client.Descriptor()
	if err := client.Load(startCtx); err != nil {
		_ = client.Unload(context.Background())
		return fmt.Errorf("plugin load: %w", err)
	}
	if err := client.Start(startCtx); err != nil {
		_ = client.Unload(context.Background())
		return fmt.Errorf("plugin start: %w", err)
	}
	encoded, _ := json.Marshal(descriptor)
	descriptorJSON, err := store.NormalizeDescriptorJSON(encoded)
	if err != nil {
		descriptorJSON = ""
	}
	keywords, err := s.store.PluginKeywords(ctx, record.ID)
	if err != nil {
		_ = client.Unload(context.Background())
		return err
	}
	commands := domain.CommandsFromSchema(descriptor.Commands)
	// Reserved roots (help, relaybot/权限) must be rejected at registration so a
	// plugin can never own a host command.
	if conflicts := router.CheckCommandConflicts([]domain.PluginSpec{{ID: record.ID, Commands: commands}}); len(conflicts) > 0 {
		_ = client.Unload(context.Background())
		return fmt.Errorf("插件命令冲突：%s", strings.Join(conflicts, "；"))
	}
	if err := s.store.ReplacePluginRoutes(ctx, record.ID, keywords, commands); err != nil {
		_ = client.Unload(context.Background())
		return err
	}
	if _, ok, _ := s.store.PluginConfig(ctx, record.ID); !ok && len(descriptor.DefaultConfig) > 0 {
		_ = s.store.SetPluginConfig(ctx, record.ID, descriptor.DefaultConfig)
	}
	if err := s.registerCapabilities(record.ID, descriptor.Capabilities); err != nil {
		_ = client.Unload(context.Background())
		return err
	}
	inst.mu.Lock()
	inst.client = client
	inst.running = true
	inst.failures = nil
	inst.plugin.DescriptorJSON = descriptorJSON
	inst.plugin.Name = descriptor.Metadata.Name
	inst.plugin.Version = descriptor.Metadata.Version
	s.scheduleIdleLocked(inst)
	inst.mu.Unlock()
	record.DescriptorJSON = descriptorJSON
	record.Name = descriptor.Metadata.Name
	record.Version = descriptor.Metadata.Version
	record.Status = "running"
	record.LastError = ""
	if err := s.store.UpsertPlugin(ctx, record); err != nil {
		s.logger.Warn("persist plugin descriptor", "plugin_id", record.ID, "error", err)
	}
	_ = s.store.UpdatePluginStatus(ctx, record.ID, "running", "")
	s.logger.Info("plugin started", "plugin_id", record.ID, "pid", client.PID())
	return nil
}

func (s *Supervisor) stopInstance(ctx context.Context, inst *instance, unload bool) {
	s.stopInstanceMode(ctx, inst, unload, false)
}

// stopInstanceKeepCapabilities is used for an idle shutdown: the process goes
// away, but the plugin still owns the capabilities it declared so routing can
// find it and start it again on the next call.
func (s *Supervisor) stopInstanceKeepCapabilities(ctx context.Context, inst *instance, unload bool) {
	s.stopInstanceMode(ctx, inst, unload, true)
}

func (s *Supervisor) stopInstanceMode(ctx context.Context, inst *instance, unload, keepCapabilities bool) {
	inst.mu.Lock()
	client := inst.client
	inst.client = nil
	inst.running = false
	inst.restart = false
	if inst.idleTimer != nil {
		inst.idleTimer.Stop()
		inst.idleTimer = nil
	}
	inst.idleGeneration++
	id := inst.plugin.ID
	inst.mu.Unlock()
	if client != nil {
		stopCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		if unload {
			_ = client.Stop(stopCtx)
			_ = client.Unload(stopCtx)
		}
		cancel()
		// Close is idempotent and releases runtime-owned resources even when the
		// process has already exited.
		_ = client.Close()
	}
	if !keepCapabilities {
		s.unregisterCapabilities(id)
	}
}

func (s *Supervisor) ensureRunning(ctx context.Context, inst *instance) error {
	// An update holds opMu while it stops, swaps and restarts the plugin. Do
	// not race it by starting the old binary; the caller can retry shortly.
	if !inst.opMu.TryLock() {
		return pluginabi.NewError(pluginabi.CategoryUnavailable, "plugin", "plugin is being updated")
	}
	defer inst.opMu.Unlock()
	inst.mu.Lock()
	running := inst.running && inst.client != nil && !inst.client.Exited()
	record := inst.plugin
	inst.mu.Unlock()
	if running {
		return nil
	}
	if !record.Enabled {
		return pluginabi.NewError(pluginabi.CategoryFailedPrecondition, "plugin", "plugin is disabled")
	}
	if err := s.startInstance(ctx, inst); err != nil {
		s.fail(inst, publicError(err))
		return pluginabi.NewError(pluginabi.CategoryUnavailable, "plugin", "plugin failed to start")
	}
	return nil
}

// beginCall marks a plugin call as in flight and pauses idle shutdown. The
// returned function must be called exactly once when the call finishes,
// including when it fails or is cancelled.
func (s *Supervisor) beginCall(inst *instance) func() {
	inst.mu.Lock()
	inst.active++
	inst.idleGeneration++
	if inst.idleTimer != nil {
		inst.idleTimer.Stop()
		inst.idleTimer = nil
	}
	inst.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			inst.mu.Lock()
			if inst.active > 0 {
				inst.active--
			}
			if inst.active == 0 {
				s.scheduleIdleLocked(inst)
			}
			inst.mu.Unlock()
		})
	}
}

// scheduleIdleLocked arms the idle timer when a plugin is running with no
// in-flight calls. The caller must hold inst.mu.
func (s *Supervisor) scheduleIdleLocked(inst *instance) {
	if inst.idleTimer != nil {
		inst.idleTimer.Stop()
		inst.idleTimer = nil
	}
	if s.cfg.PluginIdleTimeout <= 0 || !inst.running || inst.active > 0 {
		return
	}
	inst.idleGeneration++
	generation := inst.idleGeneration
	delay := time.Duration(s.cfg.PluginIdleTimeout) * time.Second
	inst.idleTimer = time.AfterFunc(delay, func() {
		s.idleStop(inst, generation)
	})
}

func (s *Supervisor) idleStop(inst *instance, generation uint64) {
	if !inst.opMu.TryLock() {
		// An update or start is in progress; try again after it settles.
		inst.mu.Lock()
		if inst.idleGeneration == generation {
			s.scheduleIdleLocked(inst)
		}
		inst.mu.Unlock()
		return
	}
	defer inst.opMu.Unlock()
	inst.mu.Lock()
	if inst.idleGeneration != generation || !inst.running || inst.active > 0 {
		inst.mu.Unlock()
		return
	}
	id := inst.plugin.ID
	inst.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	s.stopInstanceKeepCapabilities(ctx, inst, true)
	_ = s.store.UpdatePluginStatus(context.Background(), id, "idle", "")
	s.logger.Info("plugin stopped while idle", "plugin_id", id, "idle_seconds", s.cfg.PluginIdleTimeout)
}

func (s *Supervisor) fail(inst *instance, reason string) {
	inst.mu.Lock()
	if inst.restart {
		inst.mu.Unlock()
		return
	}
	now := time.Now()
	kept := inst.failures[:0]
	for _, at := range inst.failures {
		if now.Sub(at) <= failureWindow {
			kept = append(kept, at)
		}
	}
	inst.failures = append(kept, now)
	count := len(inst.failures)
	inst.restart = true
	inst.running = false
	record := inst.plugin
	inst.mu.Unlock()

	_ = s.store.UpdatePluginStatus(context.Background(), record.ID, "error", reason)
	_ = s.store.AddError(context.Background(), "plugin:"+record.ID, reason, "")
	s.logger.Warn("plugin failure", "plugin_id", record.ID, "failures", count, "reason", reason)
	if count >= maxFailures {
		_ = s.store.UpdatePluginEnabled(context.Background(), record.ID, false)
		_ = s.store.UpdatePluginStatus(context.Background(), record.ID, "disabled", "auto-disabled after repeated failures")
		_ = s.store.AddAudit(context.Background(), "system", "plugin.auto_disable", record.ID, reason)
		inst.mu.Lock()
		inst.restart = false
		inst.mu.Unlock()
		if inst.opMu.TryLock() {
			s.stopInstance(context.Background(), inst, false)
			inst.opMu.Unlock()
		}
		return
	}
	delay := process.RetryDelay(count)
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		<-timer.C
		// Wait for an in-flight install/update to finish before restarting.
		inst.opMu.Lock()
		defer inst.opMu.Unlock()
		inst.mu.Lock()
		inst.restart = false
		enabled := inst.plugin.Enabled
		inst.mu.Unlock()
		if !enabled {
			return
		}
		restartRecord, found, err := s.store.GetPlugin(context.Background(), record.ID)
		if err != nil || !found || !restartRecord.Enabled {
			return
		}
		inst.mu.Lock()
		inst.plugin = restartRecord
		inst.mu.Unlock()
		s.stopInstance(context.Background(), inst, false)
		restartCtx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if err := s.startInstance(restartCtx, inst); err != nil {
			s.logger.Error("plugin restart failed", "plugin_id", record.ID, "error", err)
		}
	}()
}

func (s *Supervisor) observeCallError(inst *instance, err error) {
	if err == nil {
		return
	}
	var apiErr *pluginabi.Error
	if errors.As(err, &apiErr) {
		switch apiErr.Category {
		case pluginabi.CategoryUnavailable, pluginabi.CategoryInternal, pluginabi.CategoryDeadlineExceeded:
			s.fail(inst, publicError(err))
		}
		return
	}
	s.fail(inst, "plugin call failed")
}

func (s *Supervisor) recordCall(ctx context.Context, pluginID, kind, conversation, sender string, callErr error, started time.Time) {
	outcome := "ok"
	text := ""
	if callErr != nil {
		outcome = "error"
		text = publicError(callErr)
	}
	_ = s.store.RecordPluginCall(ctx, pluginID, "", kind, conversation, sender, outcome, text, started, time.Since(started))
}

func (s *Supervisor) timeoutFor(inst *instance, capabilityName string) time.Duration {
	if strings.EqualFold(strings.TrimSpace(capabilityName), domain.CapabilityAI) {
		return aiTimeout
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return timeoutFor(inst.plugin.TimeoutSeconds)
}

// timeoutForRequest uses the plugin's configured timeout for every call.
func (s *Supervisor) timeoutForRequest(inst *instance, request pluginabi.CapabilityRequest) time.Duration {
	return s.timeoutFor(inst, request.Name)
}

func timeoutFor(seconds int) time.Duration {
	if seconds <= 0 {
		seconds = 15
	}
	if seconds > 300 {
		seconds = 300
	}
	return time.Duration(seconds) * time.Second
}

func boundedContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func normalizeConcurrency(value int) int {
	if value < 1 {
		return 1
	}
	if value > 16 {
		return 16
	}
	return value
}

// registerCapabilities records that a plugin provides a capability. The same
// capability name may be provided by several plugins: the engine routes
// keyword/AI calls by plugin ID, and per-plugin admin capabilities are called
// by plugin ID too. Cross-plugin CallFrom refuses ambiguous names.
func (s *Supervisor) registerCapabilities(pluginID string, specs []pluginabi.CapabilitySpec) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, spec := range specs {
		name := strings.ToLower(strings.TrimSpace(spec.Name))
		if name == "" {
			continue
		}
		owners := s.capOwners[name]
		exists := false
		for _, owner := range owners {
			if owner == pluginID {
				exists = true
				break
			}
		}
		if !exists {
			s.capOwners[name] = append(owners, pluginID)
		}
	}
	return nil
}

func (s *Supervisor) unregisterCapabilities(pluginID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, owners := range s.capOwners {
		remaining := owners[:0]
		for _, owner := range owners {
			if owner != pluginID {
				remaining = append(remaining, owner)
			}
		}
		if len(remaining) == 0 {
			delete(s.capOwners, name)
			continue
		}
		s.capOwners[name] = remaining
	}
}

func publicError(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *pluginabi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Error()
	}
	text := err.Error()
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}

func fileSHA256(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func safeJoin(root, name string) (string, error) {
	if strings.TrimSpace(name) == "" {
		return "", errors.New("executable is empty")
	}
	joined := filepath.Join(root, filepath.FromSlash(name))
	relative, err := filepath.Rel(root, joined)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes install directory")
	}
	return joined, nil
}
