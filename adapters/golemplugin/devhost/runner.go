package devhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/plugin"
	hclog "github.com/hashicorp/go-hclog"
	hpluginrunner "github.com/hashicorp/go-plugin/runner"

	"relaybot/adapters/golemplugin/devbridge/protocol"
	"relaybot/internal/pluginproc"
	"relaybot/internal/process"
)

const (
	defaultConcurrency  = 4
	defaultTimeout      = 15 * time.Second
	defaultReconnectMin = time.Second
	defaultReconnectMax = 30 * time.Second
)

// Options configures a development host run.
type Options struct {
	Dir          string
	ManifestPath string
	ServerURL    string
	Token        string
	DataRoot     string
	HostLabel    string
	Timeout      time.Duration
	Concurrency  int
	ReconnectMin time.Duration
	ReconnectMax time.Duration
	Logger       *slog.Logger
}

type job struct {
	sessionID string
	frame     protocol.Frame
}

type streamClosed struct {
	reason string
}

func (e *streamClosed) Error() string { return "development bridge closed the stream: " + e.reason }

type sessionRef struct {
	mu sync.RWMutex
	id string
}

func (r *sessionRef) Set(value string) {
	r.mu.Lock()
	r.id = value
	r.mu.Unlock()
}

func (r *sessionRef) Get() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.id
}

// Run starts the plugin locally, registers it with the bridge, and serves
// invokes until the context is cancelled or a fatal error occurs.
func Run(ctx context.Context, options Options) (err error) {
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.Timeout <= 0 {
		options.Timeout = defaultTimeout
	}
	if options.Concurrency <= 0 {
		options.Concurrency = defaultConcurrency
	}
	if options.Concurrency > 16 {
		options.Concurrency = 16
	}
	if options.ReconnectMin <= 0 {
		options.ReconnectMin = defaultReconnectMin
	}
	if options.ReconnectMax < options.ReconnectMin {
		options.ReconnectMax = defaultReconnectMax
	}
	manifest, err := LoadManifest(options.Dir, options.ManifestPath)
	if err != nil {
		return err
	}
	bridge, err := NewBridge(options.ServerURL, options.Token, options.Logger)
	if err != nil {
		return err
	}
	root := strings.TrimSpace(options.DataRoot)
	if root == "" {
		root = ".relaybot-dev"
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve data root: %w", err)
	}
	pluginRoot := filepath.Join(absoluteRoot, "plugins", manifest.ID)
	dataDir := filepath.Join(pluginRoot, "data")
	runDir := filepath.Join(pluginRoot, "run")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create plugin data directory: %w", err)
	}
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return fmt.Errorf("create plugin run directory: %w", err)
	}
	lockPath := filepath.Join(runDir, "plugin-"+manifest.ID+".lock")
	config := &FileConfig{Path: filepath.Join(pluginRoot, "config.toml")}
	configBytes, err := config.Read(ctx)
	if err != nil {
		return err
	}

	ref := &sessionRef{}
	invoke := func(callCtx context.Context, method string, params, result any) error {
		sessionID := sessionIDFromContext(callCtx)
		if sessionID == "" {
			sessionID = ref.Get()
		}
		if sessionID == "" {
			return sdk.NewError(sdk.CategoryUnavailable, method, "dev host is not registered")
		}
		return bridge.HostInvoke(callCtx, sessionID, method, params, result)
	}

	command := exec.Command(manifest.Executable)
	command.Dir = manifest.Dir
	environment := scrubbedEnvironment(lockPath)
	command.Env = environment
	jobObject, err := process.NewJob(0)
	if err != nil {
		return fmt.Errorf("create plugin job object: %w", err)
	}
	defer func() { _ = jobObject.Close() }()
	startCtx, cancelStart := context.WithTimeout(ctx, 30*time.Second)
	client, err := plugin.Start(startCtx, plugin.ClientOptions{
		Command:  command,
		PluginID: manifest.ID,
		RunnerFunc: func(logger hclog.Logger, spec *exec.Cmd, _ string) (hpluginrunner.Runner, error) {
			return pluginproc.New(logger, pluginproc.Options{
				Executable: manifest.Executable, Dir: manifest.Dir,
				Environment: environment, Spec: spec,
				ExpectedPath: manifest.Executable, Job: jobObject,
			})
		},
		Host:         NewHost(invoke),
		ConfigClient: config,
		Config:       configBytes,
		DataRoot:     dataDir,
		StartTimeout: 20 * time.Second,
		Logger:       options.Logger,
	})
	cancelStart()
	if err != nil {
		return fmt.Errorf("start plugin: %w", err)
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if sessionID := ref.Get(); sessionID != "" {
			closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = bridge.Close(closeCtx, sessionID)
			closeCancel()
		}
		_ = client.Stop(stopCtx)
		_ = client.Unload(stopCtx)
		_ = client.Close()
	}()

	loadCtx, cancelLoad := context.WithTimeout(ctx, 20*time.Second)
	err = client.Load(loadCtx)
	cancelLoad()
	if err != nil {
		return fmt.Errorf("load plugin: %w", err)
	}
	startPluginCtx, cancelPluginStart := context.WithTimeout(ctx, 20*time.Second)
	err = client.Start(startPluginCtx)
	cancelPluginStart()
	if err != nil {
		return fmt.Errorf("start plugin lifecycle: %w", err)
	}

	descriptor := client.Descriptor()
	descriptorJSON, err := json.Marshal(descriptor)
	if err != nil {
		return fmt.Errorf("encode plugin descriptor: %w", err)
	}
	hostLabel := strings.TrimSpace(options.HostLabel)
	if hostLabel == "" {
		hostLabel, _ = os.Hostname()
	}
	pid, _ := strconv.Atoi(client.PID())
	request := protocol.RegisterRequest{
		V: protocol.Version, PluginID: manifest.ID,
		Name: manifest.Name, Version: manifest.Version,
		HostLabel: hostLabel, PID: pid, Concurrency: options.Concurrency,
		Descriptor: descriptorJSON, Keywords: manifestKeywords(manifest),
	}

	runCtx, stopRun := context.WithCancel(ctx)
	var crashed atomic.Bool
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
				if client.Exited() {
					crashed.Store(true)
					stopRun()
					return
				}
			}
		}
	}()

	jobs := make(chan job, options.Concurrency*2)
	var workers sync.WaitGroup
	for index := 0; index < options.Concurrency; index++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for item := range jobs {
				started := time.Now()
				result := executeJob(runCtx, client, item, options.Timeout, options.Logger)
				options.Logger.Debug("dev host invoke completed",
					"kind", item.frame.Kind, "request_id", item.frame.RequestID,
					"ok", result.OK, "duration", time.Since(started).String())
				postCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				if postErr := bridge.PostResult(postCtx, item.sessionID, result); postErr != nil {
					options.Logger.Warn("post dev bridge result", "plugin_id", manifest.ID, "error", postErr)
				}
				cancel()
			}
		}()
	}
	defer func() {
		stopRun()
		close(jobs)
		workers.Wait()
	}()

	backoff := options.ReconnectMin
	for {
		if runCtx.Err() != nil {
			break
		}
		response, registerErr := bridge.Register(runCtx, request)
		if registerErr != nil {
			if runCtx.Err() != nil {
				break
			}
			if fatalBridgeError(registerErr) {
				return registerErr
			}
			options.Logger.Warn("dev bridge register failed; retrying", "plugin_id", manifest.ID, "error", registerErr, "retry_in", backoff.String())
			if !wait(runCtx, withJitter(backoff)) {
				break
			}
			backoff = growBackoff(backoff, options.ReconnectMax)
			continue
		}
		backoff = options.ReconnectMin
		ref.Set(response.SessionID)
		options.Logger.Info("dev bridge session registered",
			"plugin_id", manifest.ID, "session", shortSession(response.SessionID), "server", options.ServerURL)
		streamErr := bridge.Stream(runCtx, response.SessionID, func(frame protocol.Frame) error {
			switch frame.Type {
			case "heartbeat":
				return nil
			case "close":
				return &streamClosed{reason: frame.Reason}
			case "invoke":
				if enqueueErr := enqueue(runCtx, jobs, bridge, response.SessionID, frame, options.Logger); enqueueErr != nil {
					return enqueueErr
				}
				return nil
			default:
				return fmt.Errorf("unsupported bridge frame type %q", frame.Type)
			}
		})
		ref.Set("")
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = bridge.Close(closeCtx, response.SessionID)
		closeCancel()
		if runCtx.Err() != nil {
			break
		}
		if fatalBridgeError(streamErr) {
			return streamErr
		}
		options.Logger.Warn("dev bridge stream ended; reconnecting", "plugin_id", manifest.ID, "error", streamErr, "retry_in", backoff.String())
		if !wait(runCtx, withJitter(backoff)) {
			break
		}
		backoff = growBackoff(backoff, options.ReconnectMax)
	}
	if crashed.Load() {
		return fmt.Errorf("plugin %s process exited; rerun the dev host", manifest.ID)
	}
	return nil
}

func enqueue(ctx context.Context, jobs chan<- job, bridge *Bridge, sessionID string, frame protocol.Frame, logger *slog.Logger) error {
	if strings.TrimSpace(frame.RequestID) == "" {
		return nil
	}
	select {
	case jobs <- job{sessionID: sessionID, frame: frame}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	default:
		result := failureResult(frame, sdk.CategoryResourceExhausted, "dev host queue is full")
		go func() {
			postCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := bridge.PostResult(postCtx, sessionID, result); err != nil {
				logger.Warn("post queue-full result", "error", err)
			}
		}()
		return nil
	}
}

func executeJob(ctx context.Context, client *plugin.Client, item job, fallbackTimeout time.Duration, logger *slog.Logger) (result protocol.ResultRequest) {
	result = protocol.ResultRequest{V: protocol.Version, RequestID: item.frame.RequestID, Kind: item.frame.Kind}
	defer func() {
		if value := recover(); value != nil {
			logger.Error("dev host invoke panic", "panic", value)
			result = failureResult(item.frame, sdk.CategoryInternal, "plugin handler panicked")
		}
	}()
	timeout := fallbackTimeout
	if item.frame.TimeoutMS > 0 {
		timeout = time.Duration(item.frame.TimeoutMS) * time.Millisecond
	}
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > 5*time.Minute {
		timeout = 5 * time.Minute
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	callCtx = withSessionID(callCtx, item.sessionID)
	switch item.frame.Kind {
	case "capability":
		request, err := item.frame.Capability.ToSDK()
		if err != nil {
			return failureResult(item.frame, sdk.CategoryInvalidArgument, err.Error())
		}
		value, err := client.HandleCapability(callCtx, request)
		if err != nil {
			logger.Debug("dev host capability failed", "error", err)
			return failureFromError(item.frame, err)
		}
		result.OK = true
		result.Result = protocol.CapabilityResultToDTO(value)
		return result
	case "command":
		invocation, err := item.frame.Command.ToSDK()
		if err != nil {
			return failureResult(item.frame, sdk.CategoryInvalidArgument, err.Error())
		}
		if err := client.HandleCommand(callCtx, invocation); err != nil {
			logger.Debug("dev host command failed", "error", err)
			return failureFromError(item.frame, err)
		}
		result.OK = true
		return result
	default:
		return failureResult(item.frame, sdk.CategoryInvalidArgument, "unsupported invoke kind")
	}
}

func failureResult(frame protocol.Frame, category sdk.Category, reason string) protocol.ResultRequest {
	return failureFromError(frame, sdk.NewError(category, "devbridge.invoke", reason))
}

func failureFromError(frame protocol.Frame, err error) protocol.ResultRequest {
	errorDTO := protocol.ErrorFromSDK(err)
	if errorDTO == nil {
		errorDTO = protocol.ErrorFromSDK(sdk.NewError(sdk.CategoryInternal, "devbridge.invoke", "plugin handler failed"))
	}
	return protocol.ResultRequest{
		V: protocol.Version, RequestID: frame.RequestID, Kind: frame.Kind, OK: false, Error: errorDTO,
	}
}

func fatalBridgeError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Fatal()
	}
	var closed *streamClosed
	if errors.As(err, &closed) {
		return closed.reason == "replaced"
	}
	return false
}

func scrubbedEnvironment(lockPath string) []string {
	environment := make([]string, 0, len(os.Environ())+1)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if upper == "RELAYBOT_DEV_TOKEN" || upper == "RELAYBOT_DEV_TOKEN_FILE" ||
			strings.Contains(upper, "TOKEN") || strings.Contains(upper, "SECRET") {
			continue
		}
		if upper == "GOLEM_PLUGIN_LOCK_PATH" {
			continue
		}
		environment = append(environment, entry)
	}
	return append(environment, "GOLEM_PLUGIN_LOCK_PATH="+lockPath)
}

func manifestKeywords(manifest Manifest) []protocol.KeywordDTO {
	result := make([]protocol.KeywordDTO, 0, len(manifest.Keywords))
	for _, keyword := range manifest.Keywords {
		if strings.TrimSpace(keyword.Keyword) == "" {
			continue
		}
		result = append(result, protocol.KeywordDTO{
			Keyword: keyword.Keyword, Aliases: append([]string(nil), keyword.Aliases...),
		})
	}
	return result
}

func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func growBackoff(current, maximum time.Duration) time.Duration {
	next := current * 2
	if next > maximum {
		return maximum
	}
	return next
}

func withJitter(value time.Duration) time.Duration {
	if value <= 0 {
		return value
	}
	jitter := time.Duration(int64(value) / 5)
	if jitter <= 0 {
		return value
	}
	return value + time.Duration(time.Now().UnixNano()%int64(jitter))
}

func shortSession(value string) string {
	if len(value) <= 8 {
		return value
	}
	return value[:8]
}
