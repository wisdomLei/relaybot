// Package coremgr owns the Golem Core child process: it generates a loopback-
// only configuration, keeps the bearer token out of logs and the panel, starts
// the process inside the platform's process sandbox (a Job Object on Windows,
// a process group on Unix), and restarts it with backoff. On platforms without
// Golem Core the manager can be created in disabled mode.
package coremgr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"relaybot/adapters/wechat/core"
	"relaybot/internal/process"
	"relaybot/internal/security"
)

const (
	defaultStartTimeout = 45 * time.Second
	probeInterval       = 500 * time.Millisecond
	tokenFileName       = "core-token.txt"
)

type Options struct {
	Executable string
	WorkDir    string
	Addr       string
	DataDir    string
	Logger     *slog.Logger
}

type Status struct {
	Running   bool      `json:"running"`
	Managed   bool      `json:"managed"`
	PID       int       `json:"pid"`
	Restarts  int       `json:"restarts"`
	LastError string    `json:"last_error"`
	StartedAt time.Time `json:"started_at"`
	Addr      string    `json:"addr"`
}

type Manager struct {
	opts   Options
	logger *slog.Logger
	token  string
	client *core.Client
	// disabled is set when the host runs without Golem Core, for example on a
	// platform where the WeChat channel cannot be installed. Every Core-backed
	// method then fails fast instead of trying to start a missing executable.
	disabled bool

	mu        sync.Mutex
	running   bool
	managed   bool
	stopping  bool
	pid       int
	identity  process.Identity
	job       *process.Job
	cmd       *exec.Cmd
	waitCh    chan error
	lastError string
	restarts  int
	startedAt time.Time

	loginMu    sync.Mutex
	loginRun   bool
	loginStop  context.CancelFunc
	loginReady chan struct{}
	loginQR    core.QRCode
	loginErr   string
}

func New(options Options) (*Manager, error) {
	if strings.TrimSpace(options.Addr) == "" {
		return nil, errors.New("core address is empty")
	}
	if strings.TrimSpace(options.WorkDir) == "" {
		return nil, errors.New("core work directory is empty")
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if err := os.MkdirAll(filepath.Join(options.WorkDir, "data"), 0o700); err != nil {
		return nil, fmt.Errorf("create core data directory: %w", err)
	}
	token, err := loadOrCreateToken(options.DataDir)
	if err != nil {
		return nil, err
	}
	manager := &Manager{
		opts:   options,
		logger: options.Logger.With("component", "coremgr"),
		token:  token,
		client: core.NewClient(options.Addr, token),
	}
	return manager, nil
}

// ErrDisabled reports that this host instance has no Golem Core. The panel and
// the WeChat channel surface it in place of a connection error.
var ErrDisabled = errors.New("Golem Core is not available on this host")

// NewDisabled builds a manager for a host without Golem Core. It keeps the
// same type so the web panel and plugin host do not need nil checks; every
// Core operation returns ErrDisabled.
func NewDisabled(options Options) *Manager {
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	return &Manager{
		opts:     options,
		logger:   options.Logger.With("component", "coremgr"),
		client:   core.NewClient(options.Addr, ""),
		disabled: true,
	}
}

// Enabled reports whether this host manages a Golem Core at all. Callers use
// it to distinguish "not installed on this platform" from "temporarily down",
// so a host without the WeChat channel can still be considered ready.
func (m *Manager) Enabled() bool { return m != nil && !m.disabled }

// Client returns the shared Core HTTP client. It is valid before Core starts;
// requests simply fail until the process is reachable.
func (m *Manager) Client() *core.Client { return m.client }

func (m *Manager) Status() Status {
	if m.disabled {
		return Status{Addr: m.opts.Addr, LastError: ErrDisabled.Error()}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{
		Running: m.running, Managed: m.managed, PID: m.pid, Restarts: m.restarts,
		LastError: m.lastError, StartedAt: m.startedAt, Addr: m.opts.Addr,
	}
}

func (m *Manager) LoginStatus(ctx context.Context) (core.LoginStatus, error) {
	if m.disabled {
		return core.LoginStatus{}, ErrDisabled
	}
	return m.client.LoginStatus(ctx)
}

func (m *Manager) Account(ctx context.Context) (core.Account, error) {
	if m.disabled {
		return core.Account{}, ErrDisabled
	}
	status, err := m.client.LoginStatus(ctx)
	if err != nil {
		return core.Account{}, err
	}
	return status.Account, nil
}

// LoginQRCode returns the current login QR code. The first call opens a
// long-lived login stream to Core and later calls reuse the cached image.
// Core completes the login while that stream stays open; opening a stream per
// QR request aborts the scan and leaves Core logged out.
func (m *Manager) LoginQRCode(ctx context.Context) (core.QRCode, error) {
	if m.disabled {
		return core.QRCode{}, ErrDisabled
	}
	for {
		m.loginMu.Lock()
		if len(m.loginQR.Image) > 0 {
			code := m.loginQR
			code.Image = append([]byte(nil), code.Image...)
			m.loginMu.Unlock()
			return code, nil
		}
		if m.loginErr != "" && !m.loginRun {
			message := m.loginErr
			m.loginErr = ""
			m.loginMu.Unlock()
			return core.QRCode{}, errors.New(message)
		}
		if !m.loginRun {
			m.startLoginLocked()
		}
		ready := m.loginReady
		m.loginMu.Unlock()
		select {
		case <-ready:
		case <-ctx.Done():
			return core.QRCode{}, ctx.Err()
		}
	}
}

func (m *Manager) startLoginLocked() {
	ctx, cancel := context.WithCancel(context.Background())
	m.loginRun = true
	m.loginStop = cancel
	m.loginReady = make(chan struct{})
	m.loginQR = core.QRCode{}
	m.loginErr = ""
	go m.runLogin(ctx, m.loginReady)
}

func (m *Manager) runLogin(ctx context.Context, ready chan struct{}) {
	var once sync.Once
	signal := func() { once.Do(func() { close(ready) }) }
	err := m.client.StreamLogin(ctx, func(event core.LoginEvent) {
		if len(event.QRCode.Image) == 0 && strings.TrimSpace(event.QRCode.Text) == "" {
			return
		}
		m.loginMu.Lock()
		m.loginQR = event.QRCode
		m.loginErr = ""
		m.loginMu.Unlock()
		signal()
	})
	m.loginMu.Lock()
	m.loginRun = false
	m.loginStop = nil
	m.loginQR = core.QRCode{}
	if err != nil && ctx.Err() == nil {
		m.loginErr = "登录二维码会话中断，请刷新后重试"
		m.logger.Warn("core login stream ended", "error", err)
	}
	m.loginMu.Unlock()
	signal()
}

func (m *Manager) stopLogin() {
	m.loginMu.Lock()
	cancel := m.loginStop
	m.loginRun = false
	m.loginStop = nil
	m.loginQR = core.QRCode{}
	m.loginErr = ""
	m.loginMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *Manager) Logout(ctx context.Context) error {
	if m.disabled {
		return ErrDisabled
	}
	err := m.client.Logout(ctx)
	m.stopLogin()
	return err
}

// Run supervises Core until ctx is cancelled. It returns only after the child
// process is gone or the context is done.
func (m *Manager) Run(ctx context.Context) {
	if m.disabled {
		return
	}
	failures := 0
	for {
		if ctx.Err() != nil {
			m.stop()
			return
		}
		if !m.isRunning() {
			if err := m.start(ctx); err != nil {
				if ctx.Err() != nil {
					m.stop()
					return
				}
				failures++
				delay := process.RetryDelay(failures)
				m.setError(err)
				m.logger.Error("core start failed", "error", err, "retry_in", delay.String())
				if !sleep(ctx, delay) {
					m.stop()
					return
				}
				continue
			}
			failures = 0
		}
		wait := m.currentWait()
		if wait == nil {
			// Core is externally managed; poll reachability until it goes away.
			if !sleep(ctx, 3*time.Second) {
				return
			}
			probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			probeErr := m.client.Probe(probeCtx)
			cancel()
			if probeErr != nil {
				m.mu.Lock()
				m.running = false
				m.managed = false
				m.mu.Unlock()
			}
			continue
		}
		select {
		case <-ctx.Done():
			m.stop()
			return
		case err := <-wait:
			m.mu.Lock()
			wasStopping := m.stopping
			m.running = false
			m.managed = false
			m.pid = 0
			m.waitCh = nil
			if m.job != nil {
				_ = m.job.Close()
				m.job = nil
			}
			if err != nil && !wasStopping {
				m.lastError = err.Error()
			}
			m.mu.Unlock()
			if wasStopping {
				return
			}
			failures++
			delay := process.RetryDelay(failures)
			m.logger.Warn("core exited; restarting", "error", err, "retry_in", delay.String())
			if !sleep(ctx, delay) {
				return
			}
		}
	}
}

// Stop terminates a managed Core process and waits for it to exit.
func (m *Manager) Stop(ctx context.Context) error {
	if m.disabled {
		return nil
	}
	m.stopLogin()
	m.mu.Lock()
	m.stopping = true
	m.mu.Unlock()
	return m.stopContext(ctx)
}

func (m *Manager) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = m.stopContext(ctx)
}

func (m *Manager) stopContext(ctx context.Context) error {
	m.stopLogin()
	m.mu.Lock()
	m.stopping = true
	identity := m.identity
	job := m.job
	wait := m.waitCh
	managed := m.managed
	m.mu.Unlock()
	if !managed || identity.PID == 0 {
		return nil
	}
	_ = process.KillExact(identity)
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
		case <-time.After(10 * time.Second):
		}
	}
	if job != nil {
		_ = job.Close()
	}
	m.mu.Lock()
	m.running = false
	m.managed = false
	m.pid = 0
	m.waitCh = nil
	m.job = nil
	m.mu.Unlock()
	return nil
}

func (m *Manager) start(ctx context.Context) error {
	if err := m.ensureConfig(); err != nil {
		return err
	}
	if reachable(m.opts.Addr) {
		m.mu.Lock()
		m.running = true
		m.managed = false
		m.startedAt = time.Now()
		m.lastError = ""
		m.mu.Unlock()
		m.logger.Info("using existing core process", "addr", m.opts.Addr)
		return nil
	}
	executable, err := m.resolveExecutable()
	if err != nil {
		return err
	}
	job, err := process.NewJob(512 << 20)
	if err != nil {
		return err
	}
	cmd := exec.Command(executable)
	cmd.Dir = m.opts.WorkDir
	process.ConfigureSuspendedHidden(cmd)
	if err := cmd.Start(); err != nil {
		_ = job.Close()
		return fmt.Errorf("start core: %w", err)
	}
	pid := cmd.Process.Pid
	identity, err := process.Identify(pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = job.Close()
		return fmt.Errorf("identify core process: %w", err)
	}
	if err := job.Assign(pid); err != nil {
		_ = process.KillExact(identity)
		_ = cmd.Wait()
		_ = job.Close()
		return err
	}
	if err := process.ResumeThreads(pid); err != nil {
		_ = process.KillExact(identity)
		_ = cmd.Wait()
		_ = job.Close()
		return err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	m.mu.Lock()
	m.running = true
	m.managed = true
	m.pid = pid
	m.identity = identity
	m.job = job
	m.cmd = cmd
	m.waitCh = waitCh
	m.startedAt = time.Now()
	m.lastError = ""
	m.restarts++
	m.mu.Unlock()
	m.logger.Info("core process started", "pid", pid, "addr", m.opts.Addr, "path", executable)

	startCtx, cancel := context.WithTimeout(ctx, defaultStartTimeout)
	defer cancel()
	for {
		probeCtx, probeCancel := context.WithTimeout(startCtx, 2*time.Second)
		probeErr := m.client.Probe(probeCtx)
		probeCancel()
		if probeErr == nil {
			m.logger.Info("core web service ready", "addr", m.opts.Addr)
			return nil
		}
		select {
		case err := <-waitCh:
			m.mu.Lock()
			m.running = false
			m.managed = false
			m.pid = 0
			m.waitCh = nil
			m.mu.Unlock()
			_ = job.Close()
			return fmt.Errorf("core exited during startup: %w", err)
		case <-startCtx.Done():
			_ = process.KillExact(identity)
			return fmt.Errorf("core did not become ready at %s: %w", m.opts.Addr, probeErr)
		case <-time.After(probeInterval):
		}
	}
}

func (m *Manager) isRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

func (m *Manager) currentWait() chan error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.waitCh
}

func (m *Manager) setError(err error) {
	m.mu.Lock()
	m.lastError = err.Error()
	m.running = false
	m.mu.Unlock()
}

func (m *Manager) resolveExecutable() (string, error) {
	if _, err := os.Stat(m.opts.Executable); err == nil {
		return m.opts.Executable, nil
	}
	dir := filepath.Dir(m.opts.Executable)
	matches, _ := filepath.Glob(filepath.Join(dir, "golem-core*-windows-amd64.exe"))
	if len(matches) == 1 {
		return matches[0], nil
	}
	return "", fmt.Errorf("core executable not found at %s", m.opts.Executable)
}

// ensureConfig writes a loopback-only Core configuration on every start. The
// license is taken from RELAYBOT_CORE_LICENSE, data/core-license.txt, or an
// existing Core config; it is never logged.
func (m *Manager) ensureConfig() error {
	host, port, err := net.SplitHostPort(strings.TrimSpace(m.opts.Addr))
	if err != nil {
		return fmt.Errorf("parse core address: %w", err)
	}
	license := m.license()
	config := fmt.Sprintf(`# Generated by relaybot; do not edit while the host is running.
[core]
license = '%s'
print_banner = false
ignore_history = true
ignore_timeout = 10
random_delay = false
random_delay_min = 1000
random_delay_max = 3000
random_delay_strategy = 'pending'
custom_info = ''
qrcode_api = 'https://api.qrtool.cn/?text='

[device]
id = ''
name = ''
type = 'win'

[proxy]
url = ''

[server]
enable = true
host = '%s'
port = %s
token = '%s'

[push]
channels = ['sse']

[storage]
encrypt = false
encrypt_key = ''

[log]
level = 'info'
output = 'both'
ansi = false
max_size = 100
max_age = 7
`, strings.ReplaceAll(license, "'", "\\'"), escapeConfig(host), port, m.token)
	path := filepath.Join(m.opts.WorkDir, "data", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if existing, err := os.ReadFile(path); err == nil && string(existing) == config {
		return nil
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, []byte(config), 0o600); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	_ = security.ProtectFile(path)
	return nil
}

func escapeConfig(value string) string {
	return strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "'", "\\'")
}

var licensePattern = regexp.MustCompile(`(?m)^license\s*=\s*['"]([^'"]*)['"]`)

func (m *Manager) license() string {
	if value := strings.TrimSpace(os.Getenv("RELAYBOT_CORE_LICENSE")); value != "" {
		return value
	}
	candidates := []string{
		filepath.Join(m.opts.DataDir, "core-license.txt"),
		filepath.Join(m.opts.DataDir, "config.toml"),
		filepath.Join(m.opts.WorkDir, "data", "config.toml"),
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		match := licensePattern.FindSubmatch(data)
		if len(match) == 2 {
			if value := strings.TrimSpace(string(match[1])); value != "" {
				return value
			}
		}
		// core-license.txt may hold the bare license string rather than a
		// TOML assignment; accept it only when it is a single line.
		if path == filepath.Join(m.opts.DataDir, "core-license.txt") {
			if value := strings.TrimSpace(string(data)); value != "" && !strings.ContainsAny(value, "\r\n") {
				return value
			}
		}
	}
	return ""
}

func loadOrCreateToken(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(dataDir, tokenFileName)
	if data, err := os.ReadFile(path); err == nil {
		value := strings.TrimSpace(string(data))
		if value != "" {
			return value, nil
		}
	}
	token, err := security.RandomToken(32)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
		return "", err
	}
	_ = security.ProtectFile(path)
	return token, nil
}

func reachable(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func sleep(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
