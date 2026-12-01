package pluginproc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin/runner"
	"relaybot/internal/process"
)

var _ runner.Runner = (*Runner)(nil)

// Options binds a go-plugin RunnerFunc to one trusted executable and its Job
// Object. The process is created suspended so no plugin code can run before the
// Job assignment and identity checks complete.
type Options struct {
	Executable   string
	Args         []string
	Dir          string
	Environment  []string
	Spec         *exec.Cmd
	ExpectedPath string
	Job          *process.Job
}

type Runner struct {
	logger   hclog.Logger
	cmd      *exec.Cmd
	stdout   io.ReadCloser
	stderr   io.ReadCloser
	job      *process.Job
	path     string
	identity process.Identity
	pid      int
}

func New(logger hclog.Logger, options Options) (*Runner, error) {
	if strings.TrimSpace(options.Executable) == "" {
		return nil, errors.New("plugin executable is empty")
	}
	if options.Spec == nil {
		return nil, errors.New("plugin command specification is nil")
	}
	if options.Spec.Process != nil || options.Spec.ProcessState != nil {
		return nil, errors.New("plugin command specification has already been started")
	}
	if options.Job == nil {
		return nil, errors.New("plugin job object is nil")
	}
	if strings.TrimSpace(options.ExpectedPath) == "" {
		return nil, errors.New("expected plugin executable path is empty")
	}
	if logger == nil {
		logger = hclog.NewNullLogger()
	}
	// go-plugin's RunnerFunc receives a placeholder command whose only purpose
	// is to carry the handshake environment and stdin. Rebuild the command from
	// our trusted executable path, then merge that handshake data into it.
	cmd := exec.Command(options.Executable, options.Args...)
	cmd.Dir = options.Dir
	cmd.Env = mergeEnvironment(options.Environment, options.Spec.Env)
	cmd.Stdin = options.Spec.Stdin
	process.ConfigureSuspendedHidden(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("create plugin stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("create plugin stderr pipe: %w", err)
	}
	return &Runner{
		logger: logger,
		cmd:    cmd,
		stdout: stdout,
		stderr: stderr,
		job:    options.Job,
		path:   options.ExpectedPath,
	}, nil
}

func (r *Runner) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.logger.Debug("starting suspended plugin", "path", r.path, "args", r.cmd.Args)
	if err := r.cmd.Start(); err != nil {
		return fmt.Errorf("start plugin process: %w", err)
	}
	r.pid = r.cmd.Process.Pid
	identity, err := process.Identify(r.pid)
	if err != nil {
		_ = r.cmd.Process.Kill()
		_ = r.cmd.Wait()
		return fmt.Errorf("identify plugin process %d: %w", r.pid, err)
	}
	// Not every platform can report a process's executable path (macOS through
	// x/sys/unix, for example). In that case the start time in the identity is
	// the stable check: a reused PID always has a different start time.
	if identity.Executable != "" && !sameExecutable(identity.Executable, r.path) {
		_ = process.KillExact(identity)
		_ = r.cmd.Wait()
		return fmt.Errorf("plugin process %d executable %q does not match %q", r.pid, identity.Executable, r.path)
	}
	if err := r.job.Assign(r.pid); err != nil {
		_ = process.KillExact(identity)
		_ = r.cmd.Wait()
		return err
	}
	if err := process.ResumeThreads(r.pid); err != nil {
		_ = process.KillExact(identity)
		_ = r.cmd.Wait()
		return fmt.Errorf("resume plugin process %d: %w", r.pid, err)
	}
	r.identity = identity
	r.logger.Debug("plugin process started in job object", "path", r.path, "pid", r.pid)
	return nil
}

func (r *Runner) Wait(context.Context) error {
	return r.cmd.Wait()
}

func (r *Runner) Kill(context.Context) error {
	if r == nil {
		return nil
	}
	if r.identity.PID == 0 {
		if r.cmd.Process == nil {
			return nil
		}
		if err := r.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return nil
	}
	if err := process.KillExact(r.identity); err != nil {
		if !process.IsAlive(int(r.identity.PID)) {
			return nil
		}
		return err
	}
	return nil
}

func (r *Runner) Stdout() io.ReadCloser { return r.stdout }

func (r *Runner) Stderr() io.ReadCloser { return r.stderr }

func (r *Runner) Name() string { return r.path }

func (r *Runner) ID() string {
	if r.pid == 0 {
		return ""
	}
	return fmt.Sprintf("%d", r.pid)
}

func (r *Runner) Identity() process.Identity {
	if r == nil {
		return process.Identity{}
	}
	return r.identity
}

// KillExact terminates this runner's verified process identity. It refuses to
// kill a reused PID even if a stale Runner value survives unexpectedly.
func (r *Runner) KillExact() error {
	if r == nil || r.identity.PID == 0 {
		return errors.New("plugin process has not started")
	}
	return process.KillExact(r.identity)
}

func (r *Runner) PluginToHost(pluginNet, pluginAddr string) (string, string, error) {
	return pluginNet, pluginAddr, nil
}

func (r *Runner) HostToPlugin(hostNet, hostAddr string) (string, string, error) {
	return hostNet, hostAddr, nil
}

func (r *Runner) Diagnose(context.Context) string {
	return fmt.Sprintf("failed to launch trusted plugin executable %s", r.path)
}

func mergeEnvironment(base, override []string) []string {
	result := append([]string(nil), base...)
	index := make(map[string]int, len(result)+len(override))
	for position, entry := range result {
		index[environmentKey(entry)] = position
	}
	for _, entry := range override {
		key := environmentKey(entry)
		if key == "" {
			continue
		}
		if position, exists := index[key]; exists {
			result[position] = entry
			continue
		}
		index[key] = len(result)
		result = append(result, entry)
	}
	return result
}

func environmentKey(entry string) string {
	if split := strings.IndexByte(entry, '='); split >= 0 {
		return strings.ToUpper(entry[:split])
	}
	return ""
}

func sameExecutable(actual, expected string) bool {
	actual = filepath.Clean(actual)
	expected = filepath.Clean(expected)
	if actual == "" || expected == "" {
		return false
	}
	if strings.EqualFold(actual, expected) {
		return true
	}
	// The kernel reports the resolved image path, so an executable reached
	// through a directory junction or symlink comes back with its real path
	// even though the command used the link path. Package upgrades keep plugin data
	// behind such a junction, so compare the resolved target and file identity
	// before rejecting the process.
	if resolved, err := filepath.EvalSymlinks(expected); err == nil &&
		strings.EqualFold(filepath.Clean(resolved), actual) {
		return true
	}
	expectedInfo, err := os.Stat(expected)
	if err != nil {
		return false
	}
	actualInfo, err := os.Stat(actual)
	if err != nil {
		return false
	}
	return os.SameFile(expectedInfo, actualInfo)
}
