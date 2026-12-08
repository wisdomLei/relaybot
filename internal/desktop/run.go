package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wisdomLei/relaybot/internal/config"
)

// Spec configures Run. The zero value is the default desktop entry: install
// root next to the executable, same executable for host and runner child modes,
// tray enabled and the panel opened in the default browser.
type Spec struct {
	// Root is the install root. It defaults to the executable's directory.
	Root string
	// ConfigPath is the relaybot.json the shell reads. It defaults to
	// RELAYBOT_CONFIG, then <Root>/relaybot.json, matching the host's
	// precedence. A relative path is resolved against Root.
	ConfigPath string
	// Executable is the process spawned with HostArgs/RunnerArgs. It defaults
	// to the current executable so a single-exe build works unchanged.
	Executable string
	// HostArgs defaults to --mode=host.
	HostArgs []string
	// RunnerArgs defaults to --mode=runner.
	RunnerArgs []string

	// NoTray disables the notification-area icon (useful for CI and tests).
	NoTray bool
	// NoBrowser suppresses opening the panel/bootstrap page.
	NoBrowser bool
	// Silent suppresses native error message boxes.
	Silent bool

	// Context stops the shell when cancelled. It is optional; Run installs its
	// own Ctrl+C/console-close handling on top of it.
	Context context.Context

	StartTimeout    time.Duration
	ShutdownTimeout time.Duration

	Logger        *slog.Logger
	OpenURL       func(string) error
	OpenDirectory func(string) error
	TrayFactory   func() (Tray, error)
}

type runtimeSpec struct {
	root            string
	configPath      string
	executable      string
	hostArgs        []string
	runnerArgs      []string
	noTray          bool
	noBrowser       bool
	silent          bool
	ctx             context.Context
	startTimeout    time.Duration
	shutdownTimeout time.Duration
	logger          *slog.Logger
	openURL         func(string) error
	openDirectory   func(string) error
	trayFactory     func() (Tray, error)
}

// Run starts the desktop shell and blocks until the user exits through the
// tray, Ctrl+C/console close, or until startup fails without a tray.
func Run(spec Spec) (runErr error) {
	resolved, closeLog, err := normalizeSpec(spec)
	if err != nil {
		return err
	}
	defer closeLog()
	logger := resolved.logger

	cfg, exists, err := LoadConfigFile(resolved.configFile())
	if err != nil {
		resolved.reportError(logger, "RelayBot 配置错误", err, false)
		return err
	}
	layout := resolved.layoutFor(cfg)

	lock, alreadyRunning, err := acquireDesktopInstance(resolved.root)
	if err != nil {
		resolved.reportError(logger, "RelayBot 单实例检查失败", err, false)
		return err
	}
	if alreadyRunning {
		runtime, url, attachErr := AttachRuntime(context.Background(), layout.DataDir)
		if attachErr == nil {
			logger.Info("attached to running RelayBot", "pid", runtime.PID, "listen", runtime.Listen)
			if !resolved.noBrowser {
				if openErr := resolved.openURL(url); openErr != nil {
					logger.Warn("open browser", "url", redactURL(url), "error", redactedError(openErr, url))
				}
			}
			return nil
		}
		wrapped := fmt.Errorf("%w: %v", errAlreadyRunning, attachErr)
		resolved.reportError(logger, "RelayBot 已在运行", wrapped, false)
		return wrapped
	}
	defer lock.Release()

	ctx, stopSignals := signal.NotifyContext(parentContext(resolved.ctx), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	var bootstrap *Bootstrap
	if !exists {
		wizard, err := NewBootstrap(BootstrapOptions{
			Root: resolved.root, ConfigPath: resolved.configPath,
			Layout: layout, Config: cfg, Logger: logger,
		})
		if err != nil {
			resolved.reportError(logger, "RelayBot 初始化失败", err, false)
			return err
		}
		bootstrap = wizard
		logger.Info("first run: waiting for bootstrap page", "addr", wizard.Listen(), "base_url", wizard.BaseURL())
		if !resolved.noBrowser {
			if err := resolved.openURL(wizard.URL()); err != nil {
				// The log must not contain the token. The user-visible message
				// keeps the full URL so the page can still be opened manually.
				logger.Warn("open bootstrap page failed",
					"base_url", wizard.BaseURL(), "error", redactedError(err, wizard.URL()))
				resolved.notifyUser("无法打开浏览器",
					fmt.Sprintf("%v\n请手动打开: %s", err, wizard.URL()))
			}
		}
		submitted, err := wizard.WaitSubmitted(ctx)
		if err != nil {
			wizard.Close()
			logger.Info("bootstrap cancelled", "error", err)
			return err
		}
		cfg = submitted
		layout = resolved.layoutFor(cfg)
	} else {
		// A healthy instance from an older build may still be running without
		// the desktop mutex; attach rather than fighting it for the port.
		if runtime, url, attachErr := AttachRuntime(ctx, layout.DataDir); attachErr == nil {
			logger.Info("attached to running RelayBot", "pid", runtime.PID, "listen", runtime.Listen)
			if !resolved.noBrowser {
				_ = resolved.openURL(url)
			}
			return nil
		}
	}

	app := newApp(resolved, cfg, layout, logger)
	app.startTray()
	startErr := app.startSession(ctx)
	if bootstrap != nil {
		if startErr != nil {
			bootstrap.Ready("", startErr)
		} else {
			bootstrap.Ready(app.panelURL(), nil)
		}
		bootstrap.Close()
	}
	if startErr != nil {
		resolved.reportError(logger, "RelayBot 启动失败", startErr, app.tray != nil)
		if app.tray == nil {
			return startErr
		}
	} else if !resolved.noBrowser {
		app.openPanel()
	}
	return app.loop(ctx)
}

func normalizeSpec(spec Spec) (runtimeSpec, func(), error) {
	executable := spec.Executable
	if executable == "" {
		current, err := os.Executable()
		if err != nil {
			return runtimeSpec{}, func() {}, fmt.Errorf("resolve executable: %w", err)
		}
		executable = current
	}
	executable, err := filepath.Abs(executable)
	if err != nil {
		return runtimeSpec{}, func() {}, fmt.Errorf("resolve executable path: %w", err)
	}
	root := spec.Root
	if root == "" {
		root = filepath.Dir(executable)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return runtimeSpec{}, func() {}, fmt.Errorf("resolve install root: %w", err)
	}
	root = filepath.Clean(root)

	// Same precedence as the host: an explicit path, then RELAYBOT_CONFIG,
	// then relaybot.json next to the install root.
	configPath := strings.TrimSpace(spec.ConfigPath)
	if configPath == "" {
		configPath = strings.TrimSpace(os.Getenv(config.EnvConfig))
	}
	if configPath == "" {
		configPath = filepath.Join(root, ConfigFileName)
	} else if !filepath.IsAbs(configPath) {
		configPath = filepath.Join(root, configPath)
	}
	configPath = filepath.Clean(configPath)

	hostArgs := spec.HostArgs
	if hostArgs == nil {
		hostArgs = []string{"--mode=host"}
	}
	runnerArgs := spec.RunnerArgs
	if runnerArgs == nil {
		runnerArgs = []string{"--mode=runner"}
	}
	startTimeout := spec.StartTimeout
	if startTimeout <= 0 {
		startTimeout = 60 * time.Second
	}
	shutdownTimeout := spec.ShutdownTimeout
	if shutdownTimeout <= 0 {
		shutdownTimeout = 30 * time.Second
	}
	openURL := spec.OpenURL
	if openURL == nil {
		openURL = openURLDefault
	}
	openDirectory := spec.OpenDirectory
	if openDirectory == nil {
		openDirectory = openPathDefault
	}
	trayFactory := spec.TrayFactory
	if trayFactory == nil {
		trayFactory = newPlatformTray
	}
	logger := spec.Logger
	closeLog := func() {}
	if logger == nil {
		logger, closeLog = defaultLogger(root)
	}
	return runtimeSpec{
		root: root, configPath: configPath, executable: executable,
		hostArgs: hostArgs, runnerArgs: runnerArgs,
		noTray: spec.NoTray, noBrowser: spec.NoBrowser, silent: spec.Silent,
		ctx:          spec.Context,
		startTimeout: startTimeout, shutdownTimeout: shutdownTimeout,
		logger: logger, openURL: openURL, openDirectory: openDirectory,
		trayFactory: trayFactory,
	}, closeLog, nil
}

// configFile is the relaybot.json this shell reads and writes. A runtimeSpec
// built directly (embedders and tests) may leave configPath empty; it then
// falls back to the install root.
func (s runtimeSpec) configFile() string {
	if s.configPath != "" {
		return s.configPath
	}
	return filepath.Join(s.root, ConfigFileName)
}

// configDir is the directory that anchors relative data_dir/log_dir values,
// matching the host's config-file-relative resolution.
func (s runtimeSpec) configDir() string {
	return filepath.Dir(s.configFile())
}

// layoutFor resolves the shell's paths from cfg. Relative values follow the
// config file's directory, exactly like the host's config.LoadWith.
func (s runtimeSpec) layoutFor(cfg Config) Layout {
	layout := LayoutFor(s.configDir(), cfg)
	layout.Root = s.root
	layout.ConfigPath = s.configFile()
	return layout
}

func parentContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func defaultLogger(root string) (*slog.Logger, func()) {
	logDir := filepath.Join(root, DefaultLogDir)
	options := &slog.HandlerOptions{Level: slog.LevelInfo}
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return slog.New(slog.NewTextHandler(os.Stderr, options)), func() {}
	}
	file, err := os.OpenFile(filepath.Join(logDir, "desktop.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return slog.New(slog.NewTextHandler(os.Stderr, options)), func() {}
	}
	handler := slog.NewTextHandler(io.MultiWriter(os.Stderr, file), options)
	return slog.New(handler), func() { _ = file.Close() }
}

func (s runtimeSpec) reportError(logger *slog.Logger, title string, err error, recoverable bool) {
	s.reportErrorText(logger, title, err, err.Error(), recoverable)
}

// reportErrorText logs logErr and shows message to the user. The two are kept
// separate so a message may include a tokenised bootstrap URL that must not
// reach the log file.
func (s runtimeSpec) reportErrorText(logger *slog.Logger, title string, logErr error,
	message string, recoverable bool) {
	logger.Error(title, "error", logErr)
	if s.silent {
		return
	}
	if recoverable {
		message += "\n\nRelayBot 仍在托盘中运行：可从托盘菜单“设置端口”修改端口，或选择“重启”。"
	}
	notifyError("RelayBot", message)
}

// notifyUser shows a native message without logging it. Use it when the
// message deliberately contains a local secret, such as a tokenised bootstrap
// URL the user still needs to open manually.
func (s runtimeSpec) notifyUser(title, message string) {
	if s.silent {
		return
	}
	notifyError(title, message)
}

type appCommand int

const (
	commandRestart appCommand = iota
	commandExit
)

type app struct {
	spec   runtimeSpec
	logger *slog.Logger

	mu       sync.RWMutex
	cfg      Config
	layout   Layout
	session  *sessionState
	tray     Tray
	settings *PortSettings

	commands     chan appCommand
	shutdownDone chan struct{}
	shutdownOnce sync.Once
}

func newApp(spec runtimeSpec, cfg Config, layout Layout, logger *slog.Logger) *app {
	return &app{
		spec: spec, cfg: cfg.Normalize(), layout: layout, logger: logger,
		commands: make(chan appCommand, 8), shutdownDone: make(chan struct{}),
	}
}

func (a *app) startTray() {
	if a.spec.noTray {
		return
	}
	tray, err := a.spec.trayFactory()
	if err != nil {
		a.logger.Warn("tray is unavailable", "error", err)
		return
	}
	if err := tray.Start(a.trayActions()); err != nil {
		a.logger.Warn("failed to start tray", "error", err)
		return
	}
	a.tray = tray
	a.logger.Info("tray icon started")
}

func (a *app) trayActions() TrayActions {
	return TrayActions{
		OpenPanel: func() { a.openPanel() },
		OpenDataDir: func() {
			layout := a.layoutSnapshot()
			if err := a.spec.openDirectory(layout.DataDir); err != nil {
				a.logger.Warn("open data directory", "error", err)
			}
		},
		OpenLogs: func() {
			layout := a.layoutSnapshot()
			if err := a.spec.openDirectory(layout.LogDir); err != nil {
				a.logger.Warn("open log directory", "error", err)
			}
		},
		Settings: func() { a.openSettings() },
		Restart:  func() { a.post(commandRestart) },
		Exit:     func() { a.post(commandExit) },
	}
}

func (a *app) startSession(ctx context.Context) error {
	a.mu.RLock()
	cfg := a.cfg
	a.mu.RUnlock()
	session := newSession(a.spec, cfg, a.logger)
	if err := session.start(ctx); err != nil {
		a.logger.Error("session start failed", "error", err)
		return err
	}
	a.mu.Lock()
	a.session = session
	a.mu.Unlock()
	a.logger.Info("host is healthy",
		"listen", session.runtime.Listen, "panel", redactURL(session.panelURL))
	return nil
}

func (a *app) restart(ctx context.Context) error {
	a.closeSettings()
	a.mu.Lock()
	old := a.session
	a.session = nil
	a.mu.Unlock()
	if old != nil {
		old.stop()
	}
	cfg, exists, err := LoadConfigFile(a.spec.configFile())
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("relaybot.json 不存在，无法重启")
	}
	a.mu.Lock()
	a.cfg = cfg.Normalize()
	a.layout = a.spec.layoutFor(a.cfg)
	a.mu.Unlock()
	return a.startSession(ctx)
}

func (a *app) loop(ctx context.Context) error {
	consoleStop := installConsoleHandler(a.consoleSignal)
	defer consoleStop()
	for {
		select {
		case <-ctx.Done():
			a.shutdown()
			return nil
		case command := <-a.commands:
			switch command {
			case commandExit:
				a.shutdown()
				return nil
			case commandRestart:
				a.logger.Info("restart requested from tray")
				if err := a.restart(ctx); err != nil {
					a.spec.reportError(a.logger, "RelayBot 重启失败", err, true)
					continue
				}
				if !a.spec.noBrowser {
					a.openPanel()
				}
			}
		}
	}
}

func (a *app) consoleSignal() {
	a.post(commandExit)
	select {
	case <-a.shutdownDone:
	case <-time.After(4 * time.Second):
	}
}

func (a *app) post(command appCommand) bool {
	select {
	case a.commands <- command:
		return true
	default:
		a.logger.Warn("desktop command queue is full", "command", command)
		return false
	}
}

func (a *app) shutdown() {
	a.shutdownOnce.Do(func() {
		a.closeSettings()
		a.mu.Lock()
		tray := a.tray
		session := a.session
		a.tray = nil
		a.session = nil
		a.mu.Unlock()
		if tray != nil {
			if err := tray.Stop(); err != nil {
				a.logger.Warn("stop tray", "error", err)
			}
		}
		if session != nil {
			session.stop()
		}
		close(a.shutdownDone)
	})
}

func (a *app) openPanel() {
	target := a.panelURL()
	if target == "" {
		a.logger.Warn("panel is not ready yet")
		return
	}
	if a.spec.noBrowser {
		a.logger.Info("panel is ready", "url", redactURL(target))
		return
	}
	if err := a.spec.openURL(target); err != nil {
		a.logger.Warn("open panel failed", "url", redactURL(target), "error", redactedError(err, target))
	}
}

func (a *app) panelURL() string {
	a.mu.RLock()
	session := a.session
	a.mu.RUnlock()
	if session == nil {
		return ""
	}
	return session.panel()
}

func (a *app) layoutSnapshot() Layout {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.session != nil {
		return a.session.layout
	}
	return a.layout
}

func (a *app) openSettings() {
	a.mu.RLock()
	cfg := a.cfg
	layout := a.layout
	if a.session != nil {
		cfg = a.session.cfg
		layout = a.session.layout
	}
	a.mu.RUnlock()

	settings, err := StartPortSettings(PortSettingsOptions{
		Root: a.spec.root, Config: cfg, Layout: layout, Logger: a.logger,
		OnSave: func(listen string) error {
			if err := SaveConfigFile(a.spec.configFile(), Config{
				DataDir: cfg.DataDir, Listen: listen, LogDir: cfg.LogDir,
			}); err != nil {
				return err
			}
			// The settings response is written before the restart happens so
			// the browser sees the confirmation page.
			a.post(commandRestart)
			return nil
		},
	})
	if err != nil {
		a.spec.reportError(a.logger, "无法打开端口设置", err, true)
		return
	}
	a.closeSettings()
	a.mu.Lock()
	a.settings = settings
	a.mu.Unlock()
	if a.spec.noBrowser {
		a.logger.Info("settings page is ready", "url", redactURL(settings.URL()))
		return
	}
	if err := a.spec.openURL(settings.URL()); err != nil {
		a.logger.Warn("open settings page failed",
			"url", redactURL(settings.URL()), "error", redactedError(err, settings.URL()))
	}
}

func (a *app) closeSettings() {
	a.mu.Lock()
	settings := a.settings
	a.settings = nil
	a.mu.Unlock()
	if settings != nil {
		settings.Close()
	}
}
