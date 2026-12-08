package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// ChildSpec describes one supervised child process.
type ChildSpec struct {
	Name            string
	Exe             string
	Args            []string
	Env             []string
	LogPath         string
	NewProcessGroup bool
}

// ChildState is a snapshot used by the tray/tests.
type ChildState struct {
	Name     string
	PID      int
	Running  bool
	Restarts int
	Failures int
}

// Supervisor starts each child, captures stdout/stderr to its log file, and
// restarts it with exponential backoff until stopped.
type Supervisor struct {
	logger  *slog.Logger
	backoff func(failures int) time.Duration
	health  time.Duration

	mu       sync.Mutex
	children map[string]*child
	order    []string
	wg       sync.WaitGroup

	ctx     context.Context
	cancel  context.CancelFunc
	started bool

	// group owns the platform job that collects the shell's children. On
	// Windows it is the Job Object that kills the runner's whole process tree
	// when the shell exits, however it exits.
	group *childGroup
}

type child struct {
	spec ChildSpec
	sup  *Supervisor

	mu       sync.Mutex
	cmd      *exec.Cmd
	exitCh   chan struct{}
	stopping bool
	restarts int
	failures int
}

// NewSupervisor returns a supervisor with the default restart schedule.
func NewSupervisor(logger *slog.Logger) *Supervisor {
	if logger == nil {
		logger = slog.Default()
	}
	return &Supervisor{
		logger:   logger,
		backoff:  DefaultBackoff,
		health:   60 * time.Second,
		children: map[string]*child{},
		group:    newChildGroup(logger),
	}
}

// DefaultBackoff matches the plugin supervisor's schedule.
func DefaultBackoff(failures int) time.Duration {
	switch {
	case failures <= 1:
		return time.Second
	case failures == 2:
		return 2 * time.Second
	case failures == 3:
		return 5 * time.Second
	case failures == 4:
		return 10 * time.Second
	default:
		return 30 * time.Second
	}
}

// Add registers a child before Start.
func (s *Supervisor) Add(spec ChildSpec) error {
	if spec.Name == "" {
		return errors.New("supervisor: child name is required")
	}
	if spec.Exe == "" {
		return fmt.Errorf("supervisor: child %s executable is required", spec.Name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.children[spec.Name]; exists {
		return fmt.Errorf("supervisor: duplicate child %q", spec.Name)
	}
	s.children[spec.Name] = &child{spec: spec, sup: s}
	s.order = append(s.order, spec.Name)
	return nil
}

// Start verifies the executables and launches every child's supervision loop.
func (s *Supervisor) Start(parent context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return errors.New("supervisor already started")
	}
	for _, name := range s.order {
		spec := s.children[name].spec
		if _, err := os.Stat(spec.Exe); err != nil {
			return fmt.Errorf("child %s executable %s: %w", name, spec.Exe, err)
		}
		if spec.LogPath != "" {
			if err := os.MkdirAll(filepath.Dir(spec.LogPath), 0o700); err != nil {
				return fmt.Errorf("create log directory for %s: %w", name, err)
			}
		}
	}
	s.ctx, s.cancel = context.WithCancel(parent)
	s.started = true
	for _, name := range s.order {
		entry := s.children[name]
		s.wg.Add(1)
		go s.run(entry)
	}
	return nil
}

func (s *Supervisor) run(c *child) {
	defer s.wg.Done()
	failures := 0
	for {
		if s.ctx.Err() != nil || c.isStopping() {
			return
		}
		cmd, closer, err := s.spawnChild(c.spec)
		if err != nil {
			failures++
			c.setFailures(failures)
			s.logger.Error("start child failed", "child", c.spec.Name, "error", err)
			if !s.sleep(failures) {
				return
			}
			continue
		}
		exitCh := make(chan struct{})
		c.setRunning(cmd, exitCh)
		startedAt := time.Now()
		s.logger.Info("child started", "child", c.spec.Name, "pid", cmd.Process.Pid)
		waitErr := cmd.Wait()
		closer()
		stopping := c.setExited(exitCh)
		if stopping || s.ctx.Err() != nil {
			s.logger.Info("child stopped", "child", c.spec.Name, "error", waitErr)
			return
		}
		failures++
		if time.Since(startedAt) >= s.health {
			// A long-lived process that eventually exits is not a crash loop.
			failures = 1
		}
		c.setFailures(failures)
		c.countRestart()
		s.logger.Warn("child exited; restarting",
			"child", c.spec.Name, "error", waitErr, "failures", failures)
		if !s.sleep(failures) {
			return
		}
	}
}

func (s *Supervisor) sleep(failures int) bool {
	delay := s.backoff(failures)
	if delay <= 0 {
		delay = time.Millisecond
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-s.ctx.Done():
		return false
	}
}

func (s *Supervisor) spawnChild(spec ChildSpec) (*exec.Cmd, func(), error) {
	file, err := os.OpenFile(spec.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", spec.LogPath, err)
	}
	cmd := exec.Command(spec.Exe, spec.Args...)
	cmd.Env = append(os.Environ(), spec.Env...)
	cmd.Stdout = file
	cmd.Stderr = file
	s.group.prepareChild(cmd, spec.NewProcessGroup)
	if err := cmd.Start(); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("start %s: %w", spec.Exe, err)
	}
	if err := s.group.attachChild(cmd); err != nil {
		// Never leave a half-started child outside the job: kill its tree and
		// reap it before reporting the start failure.
		_ = killChildTree(cmd)
		_ = cmd.Wait()
		_ = file.Close()
		return nil, nil, fmt.Errorf("start %s: %w", spec.Exe, err)
	}
	return cmd, func() { _ = file.Close() }, nil
}

// PrepareStop marks a child as stopping without terminating it. It is used
// before a graceful HTTP shutdown so the supervision loop does not restart it.
func (s *Supervisor) PrepareStop(name string) {
	if c := s.child(name); c != nil {
		c.setStopping()
	}
}

// WaitExit waits for the child's current process to exit. It returns true when
// the process is not running or exits within timeout.
func (s *Supervisor) WaitExit(name string, timeout time.Duration) bool {
	c := s.child(name)
	if c == nil {
		return true
	}
	exitCh := c.currentExit()
	if exitCh == nil {
		return true
	}
	if timeout <= 0 {
		select {
		case <-exitCh:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-exitCh:
		return true
	case <-timer.C:
		return false
	}
}

// StopChild stops one child. With graceful=true it first tries an interrupt
// event (Windows CTRL_BREAK to the child's process group), then kills after the
// timeout.
func (s *Supervisor) StopChild(name string, graceful bool, timeout time.Duration) error {
	c := s.child(name)
	if c == nil {
		return fmt.Errorf("supervisor: unknown child %q", name)
	}
	c.setStopping()
	cmd, exitCh := c.current()
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	if graceful && c.spec.NewProcessGroup {
		if err := interruptChildProcess(cmd); err == nil {
			if waitChannel(exitCh, timeout) {
				return nil
			}
		}
	}
	if err := killChildTree(cmd); err != nil {
		return fmt.Errorf("stop child %s: %w", name, err)
	}
	if waitChannel(exitCh, timeout) {
		return nil
	}
	return fmt.Errorf("child %s did not exit within %s", name, timeout)
}

// StopAll stops every child and waits for the supervision loops. It is safe to
// call more than once.
func (s *Supervisor) StopAll(timeout time.Duration) {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return
	}
	entries := make([]*child, 0, len(s.order))
	for _, name := range s.order {
		entries = append(entries, s.children[name])
	}
	s.mu.Unlock()

	for _, c := range entries {
		c.setStopping()
	}
	if s.cancel != nil {
		s.cancel()
	}
	for _, c := range entries {
		if cmd, _ := c.current(); cmd != nil && cmd.Process != nil {
			// Kill the whole tree: a runner may have started adapters which in
			// turn started their own platform core.
			_ = killChildTree(cmd)
		}
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	if timeout <= 0 {
		<-done
	} else {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			s.logger.Error("supervisor shutdown timed out")
		}
	}
	// Closing the job is the last-resort cleanup: it covers a child that
	// ignored the tree kill or escaped it (and, on a hard process exit, the OS
	// closes the same handle).
	s.group.close()
}

// Stats snapshots every child.
func (s *Supervisor) Stats() []ChildState {
	s.mu.Lock()
	entries := make([]*child, 0, len(s.order))
	for _, name := range s.order {
		entries = append(entries, s.children[name])
	}
	s.mu.Unlock()
	states := make([]ChildState, 0, len(entries))
	for _, c := range entries {
		states = append(states, c.state())
	}
	return states
}

func (s *Supervisor) child(name string) *child {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.children[name]
}

func (c *child) setRunning(cmd *exec.Cmd, exitCh chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cmd = cmd
	c.exitCh = exitCh
}

func (c *child) setExited(exitCh chan struct{}) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.exitCh == exitCh {
		close(c.exitCh)
		c.exitCh = nil
		c.cmd = nil
	}
	return c.stopping
}

func (c *child) current() (*exec.Cmd, chan struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cmd, c.exitCh
}

func (c *child) currentExit() chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exitCh
}

func (c *child) setStopping() {
	c.mu.Lock()
	c.stopping = true
	c.mu.Unlock()
}

func (c *child) isStopping() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopping
}

func (c *child) setFailures(n int) {
	c.mu.Lock()
	c.failures = n
	c.mu.Unlock()
}

func (c *child) countRestart() {
	c.mu.Lock()
	c.restarts++
	c.mu.Unlock()
}

func (c *child) state() ChildState {
	c.mu.Lock()
	defer c.mu.Unlock()
	state := ChildState{
		Name: c.spec.Name, Restarts: c.restarts, Failures: c.failures,
		Running: c.cmd != nil && c.cmd.Process != nil,
	}
	if state.Running {
		state.PID = c.cmd.Process.Pid
	}
	return state
}

func waitChannel(ch chan struct{}, timeout time.Duration) bool {
	if ch == nil {
		return true
	}
	if timeout <= 0 {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}
