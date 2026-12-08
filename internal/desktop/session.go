package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// sessionState owns one host + plugin-runner generation. A restart creates a
// new session.
type sessionState struct {
	spec   runtimeSpec
	cfg    Config
	layout Layout
	logger *slog.Logger

	supervisor    *Supervisor
	shutdownToken string
	runnerToken   string
	runtime       Runtime
	panelURL      string
}

func newSession(spec runtimeSpec, cfg Config, logger *slog.Logger) *sessionState {
	cfg = cfg.Normalize()
	return &sessionState{
		spec:   spec,
		cfg:    cfg,
		layout: spec.layoutFor(cfg),
		logger: logger,
	}
}

func (s *sessionState) start(ctx context.Context) error {
	if err := os.MkdirAll(s.layout.DataDir, 0o700); err != nil {
		return fmt.Errorf("create data directory %s: %w", s.layout.DataDir, err)
	}
	if err := os.MkdirAll(s.layout.LogDir, 0o700); err != nil {
		return fmt.Errorf("create log directory %s: %w", s.layout.LogDir, err)
	}
	packageRoot := filepath.Join(s.layout.DataDir, "packages")
	runnerDataDir := filepath.Join(s.layout.DataDir, "plugins")
	runnerLogs := filepath.Join(s.layout.LogDir, "plugins")
	if err := os.MkdirAll(packageRoot, 0o700); err != nil {
		return fmt.Errorf("create package directory: %w", err)
	}
	if err := os.MkdirAll(runnerDataDir, 0o700); err != nil {
		return fmt.Errorf("create plugin runner data directory: %w", err)
	}
	if err := os.MkdirAll(runnerLogs, 0o700); err != nil {
		return fmt.Errorf("create plugin log directory: %w", err)
	}

	if !IsAutoListen(s.cfg.Listen) {
		if err := CheckListenAvailable(s.cfg.Listen); err != nil {
			return err
		}
	}

	shutdownToken, err := randomToken(32)
	if err != nil {
		return err
	}
	runnerToken, err := randomToken(32)
	if err != nil {
		return err
	}
	runnerListen := pickRunnerListen()

	hostEnv := []string{
		"RELAYBOT_CONFIG=" + s.layout.ConfigPath,
		"RELAYBOT_DATA_DIR=" + s.layout.DataDir,
		"RELAYBOT_LISTEN=" + s.cfg.Listen,
		"RELAYBOT_LOG_DIR=" + s.layout.LogDir,
		"RELAYBOT_PLUGIN_RUNNER_URL=http://" + runnerListen,
		"RELAYBOT_PLUGIN_RUNNER_TOKEN=" + runnerToken,
		"RELAYBOT_SHUTDOWN_TOKEN=" + shutdownToken,
	}
	runnerEnv := []string{
		"RELAYBOT_RUNNER_LISTEN=" + runnerListen,
		"RELAYBOT_RUNNER_TOKEN=" + runnerToken,
		"RELAYBOT_PACKAGE_ROOT=" + packageRoot,
		"RELAYBOT_RUNNER_DATA_DIR=" + runnerDataDir,
		"RELAYBOT_RUNNER_LOG_DIR=" + runnerLogs,
	}

	supervisor := NewSupervisor(s.logger)
	if err := supervisor.Add(ChildSpec{
		Name: "host", Exe: s.spec.executable, Args: s.spec.hostArgs,
		Env: hostEnv, LogPath: s.layout.HostLogPath,
	}); err != nil {
		return err
	}
	if err := supervisor.Add(ChildSpec{
		Name: "runner", Exe: s.spec.executable, Args: s.spec.runnerArgs,
		Env: runnerEnv, LogPath: s.layout.RunnerLogPath, NewProcessGroup: true,
	}); err != nil {
		return err
	}
	if err := supervisor.Start(ctx); err != nil {
		return err
	}
	s.supervisor = supervisor
	s.shutdownToken = shutdownToken
	s.runnerToken = runnerToken

	runtime, err := waitForRuntime(ctx, s.layout, s.spec.startTimeout)
	if err != nil {
		supervisor.StopAll(5 * time.Second)
		s.supervisor = nil
		return fmt.Errorf("host did not become healthy on %s: %w (see %s)",
			s.cfg.Listen, err, s.layout.HostLogPath)
	}

	if IsAutoListen(s.cfg.Listen) {
		// Persist the host-chosen address so the next launch is stable.
		s.cfg.Listen = runtime.Listen
		if err := SaveConfigFile(s.spec.configFile(), s.cfg); err != nil {
			s.logger.Warn("persist auto-selected listen address", "listen", runtime.Listen, "error", err)
		} else {
			s.logger.Info("persisted auto-selected listen address", "listen", runtime.Listen)
		}
		s.layout = s.spec.layoutFor(s.cfg)
	}

	target, err := resolveStartURL(ctx, s.layout, runtime)
	if err != nil {
		// The host is healthy; keep it running rather than killing it over a
		// missing token file. The tray can restart it once setup is available.
		s.logger.Warn("setup token is unavailable; opening the panel root instead", "error", err)
		base, baseErr := PanelURL(runtime.Listen)
		if baseErr != nil {
			supervisor.StopAll(5 * time.Second)
			s.supervisor = nil
			return baseErr
		}
		target = base + "/"
	}
	s.runtime = runtime
	s.panelURL = target
	return nil
}

func (s *sessionState) stop() {
	supervisor := s.supervisor
	if supervisor == nil {
		return
	}
	listen := s.runtime.Listen
	if listen == "" {
		listen = s.cfg.Listen
	}
	supervisor.PrepareStop("host")
	ctx, cancel := context.WithTimeout(context.Background(), s.spec.shutdownTimeout)
	err := requestShutdown(ctx, listen, s.shutdownToken)
	cancel()
	if err != nil {
		s.logger.Warn("graceful host shutdown failed; will force stop", "error", err)
	}
	hostExited := supervisor.WaitExit("host", s.spec.shutdownTimeout)
	if !hostExited {
		s.logger.Warn("host did not exit after shutdown request; killing it")
	}
	// Runner has no HTTP shutdown endpoint; send CTRL_BREAK to its process
	// group, then force-kill after the grace period.
	_ = supervisor.StopChild("runner", true, 5*time.Second)
	supervisor.StopAll(5 * time.Second)
	s.supervisor = nil
	s.logger.Info("desktop session stopped")
}

func (s *sessionState) panel() string { return s.panelURL }

// waitForRuntime polls <data>/runtime.json and /healthz until both are ready.
func waitForRuntime(ctx context.Context, layout Layout, timeout time.Duration) (Runtime, error) {
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	deadline, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		runtime, err := ReadRuntime(layout.DataDir)
		if err == nil {
			if healthErr := CheckHealth(deadline, runtime.Listen); healthErr == nil {
				return runtime, nil
			} else {
				lastErr = fmt.Errorf("runtime listen %s: %w", runtime.Listen, healthErr)
			}
		} else {
			lastErr = err
		}
		select {
		case <-deadline.Done():
			if lastErr == nil {
				lastErr = deadline.Err()
			}
			return Runtime{}, lastErr
		case <-ticker.C:
		}
	}
}

// resolveStartURL waits briefly for the setup token when setup is required.
func resolveStartURL(ctx context.Context, layout Layout, runtime Runtime) (string, error) {
	if !runtime.SetupRequired {
		return StartURL(layout, runtime)
	}
	deadline, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		target, err := StartURL(layout, runtime)
		if err == nil {
			return target, nil
		}
		lastErr = err
		select {
		case <-deadline.Done():
			return "", fmt.Errorf("setup is required but the setup token is unavailable: %w", lastErr)
		case <-ticker.C:
		}
	}
}

func requestShutdown(ctx context.Context, listen, token string) error {
	base, err := PanelURL(listen)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/internal/shutdown", nil)
	if err != nil {
		return err
	}
	request.Header.Set("X-RelayBot-Shutdown-Token", token)
	client := &http.Client{Timeout: 20 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("shutdown endpoint returned %s", response.Status)
	}
	return nil
}

func pickRunnerListen() string {
	// Local debugging/tests use an isolated port so they never take the
	// production runner address. Unset keeps the historical picker unchanged.
	if value := strings.TrimSpace(os.Getenv("RELAYBOT_DESKTOP_RUNNER_LISTEN")); value != "" {
		return value
	}
	const preferred = "127.0.0.1:8791"
	if listener, err := net.Listen("tcp", preferred); err == nil {
		addr := listener.Addr().String()
		_ = listener.Close()
		return addr
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return preferred
	}
	addr := listener.Addr().String()
	_ = listener.Close()
	return addr
}

// errAlreadyRunning is returned when the desktop mutex is held but the
// existing instance cannot be reached.
var errAlreadyRunning = errors.New("RelayBot is already running but its panel is unreachable")
