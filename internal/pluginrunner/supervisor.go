package pluginrunner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/scriptplugin"
)

const (
	logRotateBytes = 5 << 20
	stopGrace      = 3 * time.Second
	// stopWait bounds how long a Start waits for an in-flight Stop before it
	// reports the plugin as still running. A script stop may wait out stopGrace
	// and then close its handle with another stopGrace.
	stopWait = 2*stopGrace + time.Second
)

// Supervisor owns plugin processes for one runner. It is deliberately small:
// the host owns installation, permissions and audit; the runner only executes
// the package the host installed.
type Supervisor struct {
	root  string // package root; entries outside it are refused
	logs  string
	token string
	log   *slog.Logger

	// dataRoot holds script plugin storage. It defaults next to the package root
	// so a runner started from the host data directory keeps plugin state local.
	dataRoot string

	mu    sync.Mutex
	procs map[string]*managed
	specs map[string]StartRequest
	// group owns the platform process-group/job that collects every child this
	// runner starts. On Windows it is the Job Object that kills the whole tree
	// when the runner exits, however it exits.
	group *childGroup
	// scriptStarter and newCommand are test seams; production uses the JS
	// engine and exec.Command.
	scriptStarter func(request StartRequest, logFile *os.File, logger *slog.Logger) (scriptHandle, error)
	newCommand    func(name string, args ...string) *exec.Cmd
}

// scriptHandle is the lifecycle the supervisor needs from an in-process script
// plugin. scriptplugin.Plugin implements it.
type scriptHandle interface {
	Run(context.Context) error
	Close(context.Context) error
}

// managed is one live plugin instance: either a supervised child process or an
// in-process script instance.
type managed struct {
	cmd       *exec.Cmd
	script    scriptHandle
	cancel    context.CancelFunc
	done      chan struct{}
	doneOnce  sync.Once
	startedAt time.Time
	logFile   *os.File
	exitCode  *int
	exitedAt  time.Time

	// Script starts happen outside the supervisor lock (compiling and loading a
	// script can take time). The placeholder is inserted first so a concurrent
	// Start sees the plugin as running; started is closed when the attempt
	// succeeds or fails.
	starting bool
	started  chan struct{}

	// stopping is closed when an in-flight Stop finishes. The panel can show a
	// plugin as offline as soon as its session disappears while the runner is
	// still terminating the process; a Start that arrives in that window waits
	// for the stop instead of failing with "plugin is already running".
	stopping chan struct{}
}

func (m *managed) closeDone() {
	m.doneOnce.Do(func() { close(m.done) })
}

func (m *managed) markStarted() {
	if m.started == nil {
		return
	}
	select {
	case <-m.started:
	default:
		close(m.started)
	}
}

// beginStopping marks an in-flight Stop and returns the channel Start waits on.
// The caller holds the supervisor lock.
func (m *managed) beginStopping() chan struct{} {
	if m.stopping == nil {
		m.stopping = make(chan struct{})
	}
	return m.stopping
}

// endStopping releases Starts waiting for this Stop. The caller holds the
// supervisor lock.
func (m *managed) endStopping() {
	if m.stopping != nil {
		close(m.stopping)
		m.stopping = nil
	}
}

// waitForStop blocks while another Stop is still terminating this instance.
// It returns nil when the caller should look at the map again, and an error
// when the instance is still running (or the caller gave up).
func waitForStop(ctx context.Context, stopping chan struct{}) error {
	timer := time.NewTimer(stopWait)
	defer timer.Stop()
	select {
	case <-stopping:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("plugin is already running")
	}
}

func NewSupervisor(root, logs, token string, logger *slog.Logger) *Supervisor {
	if logger == nil {
		logger = slog.Default()
	}
	return &Supervisor{
		root: root, logs: logs, token: token,
		// Keep script storage in the host's plugin data directory
		// (<data>/plugins/<id>) so uninstalling through the host also removes
		// script state. The runner main overrides this from
		// RELAYBOT_RUNNER_DATA_DIR when the host passes it explicitly.
		dataRoot:   filepath.Join(filepath.Dir(root), "plugins"),
		log:        logger.With("component", "plugin-runner"),
		procs:      make(map[string]*managed),
		specs:      make(map[string]StartRequest),
		newCommand: exec.Command,
		group:      newChildGroup(logger),
	}
}

// SetScriptDataRoot overrides the directory that holds script plugin storage.
// The runner main sets it from RELAYBOT_RUNNER_DATA_DIR.
func (s *Supervisor) SetScriptDataRoot(root string) {
	if strings.TrimSpace(root) == "" {
		return
	}
	s.mu.Lock()
	s.dataRoot = root
	s.mu.Unlock()
}

func (s *Supervisor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/plugins/{id}/start", s.auth(s.handleStart))
	mux.HandleFunc("POST /v1/plugins/{id}/stop", s.auth(s.handleStop))
	mux.HandleFunc("POST /v1/plugins/{id}/restart", s.auth(s.handleRestart))
	mux.HandleFunc("GET /v1/plugins/{id}/status", s.auth(s.handleStatus))
	mux.HandleFunc("GET /v1/plugins/{id}/logs", s.auth(s.handleLogs))
	return mux
}

func (s *Supervisor) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		if s.token == "" || header != "Bearer "+s.token {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func (s *Supervisor) handleStart(w http.ResponseWriter, r *http.Request) {
	var request StartRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&request); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid start request"})
		return
	}
	request.PluginID = r.PathValue("id")
	status, err := s.Start(r.Context(), request)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Supervisor) handleStop(w http.ResponseWriter, r *http.Request) {
	status, err := s.Stop(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Supervisor) handleRestart(w http.ResponseWriter, r *http.Request) {
	status, err := s.Restart(r.Context(), r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (s *Supervisor) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.Status(r.PathValue("id")))
}

func (s *Supervisor) handleLogs(w http.ResponseWriter, r *http.Request) {
	tail, _ := strconv.Atoi(r.URL.Query().Get("tail"))
	if tail <= 0 || tail > 2000 {
		tail = 200
	}
	text, err := s.Logs(r.PathValue("id"), tail)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

// Start launches one plugin instance. A plugin id is single-instance: a second
// start while the first is alive is refused instead of silently forking.
func (s *Supervisor) Start(ctx context.Context, request StartRequest) (Status, error) {
	if !validID(request.PluginID) {
		return Status{}, errors.New("invalid plugin id")
	}
	entry, err := s.safeEntry(request.Entry)
	if err != nil {
		return Status{}, err
	}
	runtimeName := strings.TrimSpace(request.Runtime)
	if runtimeName == "" {
		runtimeName = pluginpkg.RuntimeProcess
	}
	switch runtimeName {
	case pluginpkg.RuntimeProcess:
		return s.startProcess(ctx, request, entry)
	case pluginpkg.RuntimeScript:
		return s.startScript(ctx, request, entry)
	default:
		return Status{}, fmt.Errorf("unsupported plugin runtime %q", runtimeName)
	}
}

func (s *Supervisor) startProcess(ctx context.Context, request StartRequest, entry string) (Status, error) {
	s.mu.Lock()
	for {
		current, exists := s.procs[request.PluginID]
		if !exists || !current.running() {
			break
		}
		stopping := current.stopping
		if stopping == nil {
			s.mu.Unlock()
			return Status{}, errors.New("plugin is already running")
		}
		// A Stop is still terminating the old instance; wait it out rather than
		// refusing a start the panel issued right after the stop.
		s.mu.Unlock()
		if err := waitForStop(ctx, stopping); err != nil {
			return Status{}, err
		}
		s.mu.Lock()
	}
	if current, exists := s.procs[request.PluginID]; exists && !current.running() {
		// Reclaim an exited record instead of letting it block a restart.
		delete(s.procs, request.PluginID)
		delete(s.specs, request.PluginID)
	}
	if err := s.guardStale(request); err != nil {
		s.log.Error("refuse plugin start", "plugin", request.PluginID, "error", err)
		s.mu.Unlock()
		return Status{}, err
	}
	logFile, err := s.openLog(request.PluginID)
	if err != nil {
		s.mu.Unlock()
		return Status{}, err
	}
	factory := s.newCommand
	if factory == nil {
		factory = exec.Command
	}
	cmd := factory(entry, request.Args...)
	cmd.Dir = request.WorkDir
	if cmd.Dir == "" {
		cmd.Dir = filepath.Dir(entry)
	}
	cmd.Env = childEnvironment(request.Env)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	// On Windows hide the child's console window and, when a Job Object is
	// available, start it suspended so it can be assigned before it runs. This
	// is the single start path shared by adapters and process plugins, so both
	// are covered. It is a no-op on other platforms.
	s.group.prepareChild(cmd)
	if err := cmd.Start(); err != nil {
		logFile.Close()
		s.mu.Unlock()
		return Status{}, fmt.Errorf("start plugin: %w", err)
	}
	if err := s.group.attachChild(cmd); err != nil {
		_ = terminateTree(cmd)
		_ = cmd.Wait()
		logFile.Close()
		s.mu.Unlock()
		return Status{}, fmt.Errorf("start plugin: %w", err)
	}
	proc := &managed{cmd: cmd, startedAt: time.Now(), logFile: logFile}
	s.procs[request.PluginID] = proc
	s.specs[request.PluginID] = request
	status := statusOf(request.PluginID, proc)
	s.mu.Unlock()

	go s.wait(request.PluginID, proc)
	s.log.Info("plugin process started", "plugin", request.PluginID, "pid", cmd.Process.Pid)
	return status, nil
}

// guardStale refuses to launch a process while a stale copy of the same
// adapter/plugin (or one of its private executables) is still alive, or while a
// fixed port the package needs is already listening. Both cases produce two
// instances fighting over the same registration or port, which is exactly the
// flap item 139 fixed. Stale matches from an earlier generation are killed
// first; whatever survives is a hard error. The caller holds the supervisor
// lock.
func (s *Supervisor) guardStale(request StartRequest) error {
	if request.Guard == nil {
		return nil
	}
	managed := make(map[int]bool, len(s.procs))
	for _, proc := range s.procs {
		if proc.cmd != nil && proc.cmd.Process != nil {
			managed[proc.cmd.Process.Pid] = true
		}
	}
	stale, err := staleProcesses(request.Guard, managed)
	if err != nil {
		return fmt.Errorf("scan stale plugin instances: %w", err)
	}
	if err := killStaleInstances(s.log, stale); err != nil {
		return err
	}
	// Windows can hold a listener a moment after its process is gone. Give a
	// stale instance's port a short grace period before declaring it busy.
	deadline := time.Now().Add(3 * time.Second)
	var busy []string
	for {
		busy = busy[:0]
		for _, port := range request.Guard.Ports {
			if portInUse(port) {
				busy = append(busy, port)
			}
		}
		if len(busy) == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(busy) > 0 {
		return fmt.Errorf("port %s is already in use; refusing to start %s so two instances cannot fight over it",
			strings.Join(busy, ", "), request.PluginID)
	}
	return nil
}

// startScript starts an in-process engine instance. It never spawns a child
// executable: the script registers with the host over the same extension
// protocol as a plugin process.
func (s *Supervisor) startScript(ctx context.Context, request StartRequest, entry string) (Status, error) {
	if request.Engine == "" {
		return Status{}, errors.New("script plugin has no engine")
	}
	if request.Engine != pluginpkg.EngineJS {
		return Status{}, fmt.Errorf("unsupported script engine %q", request.Engine)
	}
	if len(request.Manifest) == 0 {
		return Status{}, errors.New("script plugin has no approved manifest")
	}
	if strings.TrimSpace(request.Env["RELAYBOT_HOST_URL"]) == "" ||
		strings.TrimSpace(request.Env["RELAYBOT_BOOTSTRAP_TOKEN"]) == "" {
		return Status{}, errors.New("script plugin has no host credentials")
	}
	s.mu.Lock()
	for {
		current, exists := s.procs[request.PluginID]
		if !exists || !current.running() {
			break
		}
		stopping := current.stopping
		if stopping == nil {
			s.mu.Unlock()
			return Status{}, errors.New("plugin is already running")
		}
		s.mu.Unlock()
		if err := waitForStop(ctx, stopping); err != nil {
			return Status{}, err
		}
		s.mu.Lock()
	}
	if current, exists := s.procs[request.PluginID]; exists && !current.running() {
		delete(s.procs, request.PluginID)
		delete(s.specs, request.PluginID)
	}
	logFile, err := s.openLog(request.PluginID)
	if err != nil {
		s.mu.Unlock()
		return Status{}, err
	}
	logger := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelInfo}))
	starter := s.scriptStarter
	if starter == nil {
		starter = s.newScriptPlugin
	}
	// Reserve the id before leaving the lock. A concurrent Start then sees the
	// plugin as running instead of loading a second copy of the same script.
	inst := &managed{
		done: make(chan struct{}), started: make(chan struct{}),
		startedAt: time.Now(), logFile: logFile, starting: true,
	}
	s.procs[request.PluginID] = inst
	s.specs[request.PluginID] = request
	s.mu.Unlock()

	// Loading and compiling the script, including its top-level execution, is
	// outside the supervisor lock.
	handle, err := starter(request, logFile, logger)
	if err != nil {
		logFile.Close()
		s.mu.Lock()
		if current, ok := s.procs[request.PluginID]; ok && current == inst {
			delete(s.procs, request.PluginID)
			delete(s.specs, request.PluginID)
		}
		inst.closeDone()
		inst.markStarted()
		s.mu.Unlock()
		return Status{}, fmt.Errorf("start script plugin: %w", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	inst.script = handle
	inst.cancel = cancel
	inst.starting = false
	status := statusOf(request.PluginID, inst)
	s.mu.Unlock()

	go s.runScript(request.PluginID, inst, runCtx)
	inst.markStarted()
	s.log.Info("script plugin started", "plugin", request.PluginID, "engine", request.Engine)
	return status, nil
}

func (s *Supervisor) newScriptPlugin(request StartRequest, logFile *os.File, logger *slog.Logger) (scriptHandle, error) {
	manifest := append([]byte(nil), request.Manifest...)
	return scriptplugin.New(scriptplugin.Options{
		PluginID:       request.PluginID,
		Entry:          request.Entry,
		Manifest:       manifest,
		HostURL:        request.Env["RELAYBOT_HOST_URL"],
		BootstrapToken: request.Env["RELAYBOT_BOOTSTRAP_TOKEN"],
		WorkDir:        request.WorkDir,
		DataDir:        s.scriptDataDir(request.PluginID),
		Limits:         request.Limits,
		Permissions:    request.Permissions,
		Logger:         logger,
	})
}

// PluginDataDir is the per-plugin storage directory under dataRoot. dataRoot
// is the host's plugin data directory (<data>/plugins), so the result is
// <data>/plugins/<id>. The host injects the same path into process plugins via
// RELAYBOT_PLUGIN_DATA_DIR, and uninstall uses the same layout.
func PluginDataDir(dataRoot, pluginID string) string {
	return filepath.Join(dataRoot, pluginID)
}

// scriptDataDir is the per-plugin storage directory, matching the host's
// plugin data layout (<data>/plugins/<id>) used by uninstall.
func (s *Supervisor) scriptDataDir(pluginID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return PluginDataDir(s.dataRoot, pluginID)
}

func (s *Supervisor) runScript(pluginID string, inst *managed, ctx context.Context) {
	err := inst.script.Run(ctx)
	code := 0
	if err != nil && !errors.Is(err, context.Canceled) && ctx.Err() == nil {
		code = 1
		s.log.Warn("script plugin stopped", "plugin", pluginID, "error", err)
	}
	s.mu.Lock()
	if current, ok := s.procs[pluginID]; ok && current == inst {
		inst.exitCode = &code
		inst.exitedAt = time.Now()
		if inst.logFile != nil {
			inst.logFile.Close()
			inst.logFile = nil
		}
	}
	select {
	case <-inst.done:
	default:
		inst.closeDone()
	}
	s.mu.Unlock()
	s.log.Info("script plugin exited", "plugin", pluginID, "code", code)
}

func (s *Supervisor) wait(pluginID string, proc *managed) {
	err := proc.cmd.Wait()
	code := 0
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			code = exit.ExitCode()
		} else {
			code = -1
		}
	}
	s.mu.Lock()
	if current, ok := s.procs[pluginID]; ok && current == proc {
		proc.exitCode = &code
		proc.exitedAt = time.Now()
		proc.logFile.Close()
	}
	s.mu.Unlock()
	s.log.Info("plugin process exited", "plugin", pluginID, "code", code)
}

// Shutdown terminates every managed process and closes the job that owns their
// descendants. The runner calls it from its own shutdown path; when the runner
// is killed instead, closing the process closes the job handle and the OS kills
// the same set. Safe to call more than once.
func (s *Supervisor) Shutdown() {
	if !terminateChildTrees {
		// Non-Windows keeps its previous runner-exit behaviour unchanged.
		return
	}
	s.mu.Lock()
	procs := make([]*managed, 0, len(s.procs))
	for _, proc := range s.procs {
		procs = append(procs, proc)
	}
	s.mu.Unlock()
	for _, proc := range procs {
		if proc.cmd == nil || proc.cmd.Process == nil {
			continue
		}
		pid := proc.cmd.Process.Pid
		if err := terminateTree(proc.cmd); err != nil {
			s.log.Warn("terminate plugin process", "pid", pid, "error", err)
		}
	}
	s.group.close()
	// Give the tree kills a moment to land so the caller exits only after the
	// children released their ports and files.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		remaining := 0
		for _, proc := range procs {
			if proc.running() {
				remaining++
			}
		}
		s.mu.Unlock()
		if remaining == 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Stop ends the plugin instance. A graceful shutdown is the host's job (it owns
// the extension session); the runner only terminates what remains. A script
// instance is cancelled, given a short grace period, and then closed.
func (s *Supervisor) Stop(ctx context.Context, pluginID string) (Status, error) {
	s.mu.Lock()
	proc, ok := s.procs[pluginID]
	if !ok {
		s.mu.Unlock()
		return Status{PluginID: pluginID}, nil
	}
	if !proc.running() {
		delete(s.procs, pluginID)
		s.mu.Unlock()
		return Status{PluginID: pluginID, ExitCode: proc.exitCode, ExitedAt: proc.exitedAt}, nil
	}
	if proc.starting {
		// Wait for the in-progress script load to either publish its handle or
		// roll back, then stop the instance it produced.
		started := proc.started
		s.mu.Unlock()
		select {
		case <-started:
		case <-ctx.Done():
			return Status{PluginID: pluginID}, ctx.Err()
		}
		return s.Stop(ctx, pluginID)
	}
	if proc.script != nil {
		handle := proc.script
		cancel := proc.cancel
		proc.beginStopping()
		s.mu.Unlock()
		s.stopScript(ctx, pluginID, proc, handle, cancel)
		return s.finalStatus(pluginID, proc), nil
	}
	proc.beginStopping()
	s.mu.Unlock()

	if runtime.GOOS == "windows" {
		_ = terminateTree(proc.cmd)
	} else {
		_ = proc.cmd.Process.Signal(os.Interrupt)
		deadline := time.Now().Add(stopGrace)
		for time.Now().Before(deadline) {
			s.mu.Lock()
			running := proc.running()
			s.mu.Unlock()
			if !running {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = proc.cmd.Process.Kill()
	}
	deadline := time.Now().Add(stopGrace)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		running := proc.running()
		s.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	s.mu.Lock()
	status := statusOf(pluginID, proc)
	// Delete only this instance: a Start that saw the exit before this lock
	// may already have installed a replacement under the same id.
	if current, ok := s.procs[pluginID]; ok && current == proc && !proc.running() {
		delete(s.procs, pluginID)
		delete(s.specs, pluginID)
	}
	proc.endStopping()
	s.mu.Unlock()
	return status, nil
}

func (s *Supervisor) stopScript(ctx context.Context, pluginID string, inst *managed,
	handle scriptHandle, cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
	wait := stopGrace
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining > 0 && remaining < wait {
			wait = remaining
		}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-inst.done:
	case <-timer.C:
	case <-ctx.Done():
	}
	closeCtx, closeCancel := context.WithTimeout(context.Background(), stopGrace)
	_ = handle.Close(closeCtx)
	closeCancel()

	s.mu.Lock()
	if current, ok := s.procs[pluginID]; ok && current == inst {
		if inst.running() {
			code := -1
			inst.exitCode = &code
			inst.exitedAt = time.Now()
			if inst.logFile != nil {
				inst.logFile.Close()
				inst.logFile = nil
			}
		}
		delete(s.procs, pluginID)
		delete(s.specs, pluginID)
	}
	inst.endStopping()
	s.mu.Unlock()
}

func (s *Supervisor) finalStatus(pluginID string, inst *managed) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return statusOf(pluginID, inst)
}

func (s *Supervisor) Restart(ctx context.Context, pluginID string) (Status, error) {
	s.mu.Lock()
	spec, ok := s.specs[pluginID]
	s.mu.Unlock()
	if !ok {
		return Status{}, errors.New("plugin has not been started by this runner")
	}
	if _, err := s.Stop(ctx, pluginID); err != nil {
		return Status{}, err
	}
	return s.Start(ctx, spec)
}

func (s *Supervisor) Status(pluginID string) Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	proc, ok := s.procs[pluginID]
	if !ok {
		return Status{PluginID: pluginID}
	}
	return statusOf(pluginID, proc)
}

// Logs returns the last tail lines. The read is capped so one huge log cannot
// stall the panel.
func (s *Supervisor) Logs(pluginID string, tail int) (string, error) {
	if !validID(pluginID) {
		return "", errors.New("invalid plugin id")
	}
	path := filepath.Join(s.logs, pluginID+".log")
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	const window = 1 << 20
	offset := info.Size() - window
	if offset < 0 {
		offset = 0
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(file, window))
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func (s *Supervisor) safeEntry(entry string) (string, error) {
	if strings.TrimSpace(entry) == "" {
		return "", errors.New("plugin entry is empty")
	}
	absEntry, err := filepath.Abs(entry)
	if err != nil {
		return "", err
	}
	absRoot, err := filepath.Abs(s.root)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(absRoot, absEntry)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", errors.New("plugin entry is outside the package root")
	}
	info, err := os.Stat(absEntry)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("plugin entry is a directory")
	}
	return absEntry, nil
}

func (s *Supervisor) openLog(pluginID string) (*os.File, error) {
	if err := os.MkdirAll(s.logs, 0o700); err != nil {
		return nil, err
	}
	path := filepath.Join(s.logs, pluginID+".log")
	if info, err := os.Stat(path); err == nil && info.Size() > logRotateBytes {
		_ = os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

func (p *managed) running() bool {
	return p.exitCode == nil
}

func statusOf(pluginID string, proc *managed) Status {
	status := Status{PluginID: pluginID, StartedAt: proc.startedAt, ExitedAt: proc.exitedAt, ExitCode: proc.exitCode}
	if proc.running() {
		status.Running = true
		if proc.cmd != nil && proc.cmd.Process != nil {
			status.PID = proc.cmd.Process.Pid
		}
	}
	return status
}

func envPairs(env map[string]string) []string {
	pairs := make([]string, 0, len(env))
	for key, value := range env {
		pairs = append(pairs, key+"="+value)
	}
	return pairs
}

// runnerSecretEnv lists host-runner credentials that must never be inherited by
// a plugin or adapter child. A child has full user rights anyway, but handing it
// the runner API token would let one package control every other package.
var runnerSecretEnv = map[string]bool{
	"RELAYBOT_RUNNER_TOKEN":        true,
	"RELAYBOT_PLUGIN_RUNNER_TOKEN": true,
	"RELAYBOT_SHUTDOWN_TOKEN":      true,
	"RELAYBOT_EXT_TOKEN":           true,
}

// childEnvironment copies the runner's environment without host-only secrets,
// then applies the variables the host explicitly grants this child (which win
// over inherited values).
func childEnvironment(extra map[string]string) []string {
	inherited := os.Environ()
	env := make([]string, 0, len(inherited)+len(extra))
	for _, entry := range inherited {
		name, _, _ := strings.Cut(entry, "=")
		if runnerSecretEnv[strings.ToUpper(name)] {
			continue
		}
		env = append(env, entry)
	}
	return append(env, envPairs(extra)...)
}

func validID(id string) bool {
	// Adapter runner keys are "adapter-<id>" with an id of up to 64 characters,
	// so the shared runner accepts keys up to 80.
	if len(id) < 2 || len(id) > 80 {
		return false
	}
	for index, char := range id {
		switch {
		case char >= 'a' && char <= 'z', char >= '0' && char <= '9':
		case char == '.', char == '_', char == '-':
		default:
			return false
		}
		if index == 0 && !(char >= 'a' && char <= 'z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
