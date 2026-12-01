// Package toolregistry is the host's MCP tool registry. It reads tool-plugin
// records, launches local stdio MCP servers, enforces the allowlist, schema
// hashes, channel policy, risk levels and limits, and audits every call.
//
// The registry owns connections and policy. Trigger layers (AI, slash commands,
// schedules) call it; it never sends messages itself.
package toolregistry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"relaybot/internal/mcpclient"
)

// Risk levels from docs/plugin-contract.md.
const (
	RiskRead        = "read"
	RiskWrite       = "write"
	RiskExternal    = "external"
	RiskDestructive = "destructive"
)

// Server states shown in the console and /api/status.
const (
	StateStarting = "starting"
	StateReady    = "ready"
	StateDisabled = "disabled"
	StateError    = "error"
	StateStopped  = "stopped"
)

const (
	defaultTimeout    = 30 * time.Second
	defaultResultSize = 1 << 20
	defaultStartup    = 20 * time.Second
	maxResultSize     = 16 << 20
	maxArguments      = 256 << 10
)

var (
	// ErrUnknownTool means no configured server exposes the qualified name.
	ErrUnknownTool = errors.New("toolregistry: unknown tool")
	// ErrToolUnavailable means the tool exists but is disabled or its server is
	// not ready.
	ErrToolUnavailable = errors.New("toolregistry: tool unavailable")
	// ErrChannelDenied means the tool is not allowed in the caller's channel.
	ErrChannelDenied = errors.New("toolregistry: channel not allowed")
	// ErrApprovalRequired means a destructive tool was called without approval.
	ErrApprovalRequired = errors.New("toolregistry: approval required")
	// ErrRateLimited means the plugin's per-minute budget is exhausted.
	ErrRateLimited = errors.New("toolregistry: rate limit exceeded")
	// ErrInvalidArguments means the arguments are not an object or violate the
	// tool's JSON Schema.
	ErrInvalidArguments = errors.New("toolregistry: invalid arguments")
)

var (
	idPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)
	toolPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
)

// FileConfig is the on-disk shape of data/tool-plugins.json.
type FileConfig struct {
	Plugins []PluginConfig `json:"plugins"`
}

// PluginConfig describes one tool plugin. It mirrors section 5.2 of
// docs/plugin-contract.md.
type PluginConfig struct {
	ID           string            `json:"id"`
	DisplayName  string            `json:"displayName,omitempty"`
	Transport    string            `json:"transport,omitempty"`
	Command      []string          `json:"command,omitempty"`
	WorkDir      string            `json:"workDir,omitempty"`
	Env          map[string]string `json:"env,omitempty"`
	Enabled      *bool             `json:"enabled,omitempty"`
	Tools        ToolsPolicy       `json:"tools,omitempty"`
	SchemaHashes map[string]string `json:"schemaHashes,omitempty"`
	Channels     []string          `json:"channels,omitempty"`
	Risk         string            `json:"risk,omitempty"`
	Limits       Limits            `json:"limits,omitempty"`
}

// ToolsPolicy is the per-server allow/deny list. An empty allow list denies
// every tool; deny always wins.
type ToolsPolicy struct {
	Allow []string `json:"allow,omitempty"`
	Deny  []string `json:"deny,omitempty"`
}

// Limits bounds one tool plugin's resource use.
type Limits struct {
	TimeoutSeconds int   `json:"timeoutSeconds,omitempty"`
	MaxResultBytes int64 `json:"maxResultBytes,omitempty"`
	RatePerMinute  int   `json:"ratePerMinute,omitempty"`
}

// Options configures a Registry.
type Options struct {
	Logger         *slog.Logger
	ClientName     string
	Version        string
	MemoryLimit    uint64
	StartupTimeout time.Duration
	// Audit receives one record per tool call and per failed server start. It
	// must not block for long; the registry calls it on the caller's goroutine.
	Audit func(ctx context.Context, actor, action, subject, detail string)
	Now   func() time.Time
}

// CallOptions carries the caller context the registry enforces.
type CallOptions struct {
	// ChannelID is empty for console/internal calls. Tool plugins with a
	// non-empty channel list only accept calls from those channels.
	ChannelID string
	// Actor is the user or system that triggered the call; it is audited.
	Actor string
	// Approved marks a destructive call that an administrator approved.
	Approved bool
}

// ToolInfo is the sanitized tool description handed to AI and command layers.
type ToolInfo struct {
	PluginID      string          `json:"pluginId"`
	Name          string          `json:"name"`
	QualifiedName string          `json:"qualifiedName"`
	Description   string          `json:"description,omitempty"`
	InputSchema   json.RawMessage `json:"inputSchema,omitempty"`
	Risk          string          `json:"risk"`
}

// ToolStatus reports one discovered tool, including disabled ones and why.
type ToolStatus struct {
	Name          string `json:"name"`
	QualifiedName string `json:"qualifiedName"`
	Description   string `json:"description,omitempty"`
	Enabled       bool   `json:"enabled"`
	Reason        string `json:"reason,omitempty"`
	SchemaHash    string `json:"schemaHash"`
}

// ServerStatus reports one configured tool plugin.
type ServerStatus struct {
	ID          string       `json:"id"`
	DisplayName string       `json:"displayName,omitempty"`
	State       string       `json:"state"`
	Error       string       `json:"error,omitempty"`
	Risk        string       `json:"risk"`
	Channels    []string     `json:"channels,omitempty"`
	StartedAt   time.Time    `json:"startedAt,omitempty"`
	Tools       []ToolStatus `json:"tools,omitempty"`
}

// Registry is safe for concurrent use.
type Registry struct {
	opts    Options
	baseDir string

	mu      sync.RWMutex
	servers map[string]*server
	tools   map[string]*tool
	started bool
	closed  bool
}

type server struct {
	cfg PluginConfig

	mu        sync.Mutex
	state     string
	errMsg    string
	client    *mcpclient.Client
	startedAt time.Time

	callMu sync.Mutex
	calls  []time.Time
}

type tool struct {
	server   *server
	spec     mcpclient.Tool
	hash     string
	schema   *jsonschema.Schema
	disabled string
}

// Open loads a configuration file and starts every enabled server. A syntax
// error in the file is returned; a bad individual record becomes a server in
// the error state and does not stop the others.
func Open(ctx context.Context, path string, opts Options) (*Registry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config FileConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	registry := New(opts)
	registry.baseDir = filepath.Dir(path)
	if err := registry.Start(ctx, config); err != nil {
		return nil, err
	}
	return registry, nil
}

// New returns an empty registry.
func New(opts Options) *Registry {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.StartupTimeout <= 0 {
		opts.StartupTimeout = defaultStartup
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Registry{
		opts:    opts,
		servers: make(map[string]*server),
		tools:   make(map[string]*tool),
	}
}

// Start launches every enabled plugin concurrently and waits for discovery.
// Start may only be called once; it returns once every server is ready or
// failed, so a slow server cannot delay host startup indefinitely.
func (r *Registry) Start(ctx context.Context, config FileConfig) error {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return errors.New("toolregistry: registry is closed")
	}
	if r.started {
		r.mu.Unlock()
		return errors.New("toolregistry: registry is already started")
	}
	r.started = true
	r.mu.Unlock()

	var wait sync.WaitGroup
	for _, plugin := range config.Plugins {
		plugin := plugin
		wait.Add(1)
		go func() {
			defer wait.Done()
			r.startServer(ctx, plugin)
		}()
	}
	wait.Wait()
	return nil
}

func (r *Registry) startServer(parent context.Context, cfg PluginConfig) {
	slog := r.opts.Logger.With("component", "toolregistry", "plugin_id", cfg.ID)
	s := &server{cfg: cfg, state: StateStarting}
	r.mu.Lock()
	if _, exists := r.servers[cfg.ID]; exists {
		r.mu.Unlock()
		slog.Warn("duplicate tool plugin id")
		return
	}
	r.servers[cfg.ID] = s
	r.mu.Unlock()

	if err := validatePlugin(&s.cfg); err != nil {
		s.fail(err)
		r.audit(context.Background(), "toolregistry", "tool.server.error", cfg.ID, err.Error())
		slog.Warn("invalid tool plugin", "error", err)
		return
	}
	if !enabled(s.cfg.Enabled) {
		s.setState(StateDisabled, "")
		return
	}

	startCtx, cancel := context.WithTimeout(parent, r.opts.StartupTimeout)
	defer cancel()
	client, err := mcpclient.Launch(startCtx, mcpclient.Process{
		Command:     r.resolveCommand(s.cfg.Command),
		Dir:         r.resolveDir(s.cfg.WorkDir),
		Env:         envList(s.cfg.Env),
		MemoryLimit: r.opts.MemoryLimit,
	}, mcpclient.Options{
		Name:    r.clientName(),
		Version: r.opts.Version,
		Logger:  r.opts.Logger,
		Timeout: s.cfg.Limits.timeout(),
	})
	if err != nil {
		s.fail(err)
		r.audit(context.Background(), "toolregistry", "tool.server.error", s.cfg.ID, err.Error())
		slog.Warn("start MCP server", "error", err)
		return
	}
	tools, err := client.ListTools(startCtx)
	if err != nil {
		_ = client.Close()
		s.fail(fmt.Errorf("tools/list: %w", err))
		r.audit(context.Background(), "toolregistry", "tool.server.error", s.cfg.ID, err.Error())
		slog.Warn("list MCP tools", "error", err)
		return
	}
	r.install(s, client, tools)
	slog.Info("MCP server ready", "tools", len(tools))
}

// watch marks a server unhealthy when its connection ends unexpectedly. During
// Shutdown the registry clears s.client first, so a normal close is not
// reported as a crash.
func (r *Registry) watch(s *server, client *mcpclient.Client) {
	<-client.Done()
	s.mu.Lock()
	if s.client != client {
		s.mu.Unlock()
		return
	}
	s.client = nil
	s.state = StateError
	s.errMsg = "MCP server disconnected"
	s.mu.Unlock()
	r.audit(context.Background(), "toolregistry", "tool.server.error", s.cfg.ID, "MCP server disconnected")
	r.opts.Logger.Warn("MCP server disconnected", "plugin_id", s.cfg.ID)
}

func (r *Registry) install(s *server, client *mcpclient.Client, specs []mcpclient.Tool) {
	discovered := make(map[string]*tool, len(specs))
	for _, spec := range specs {
		item := buildTool(s, spec)
		if item == nil {
			continue
		}
		discovered[s.cfg.ID+"."+spec.Name] = item
	}
	s.mu.Lock()
	s.client = client
	s.state = StateReady
	s.startedAt = r.opts.Now()
	s.mu.Unlock()
	r.mu.Lock()
	for name, item := range discovered {
		r.tools[name] = item
	}
	r.mu.Unlock()
	go r.watch(s, client)
}

func buildTool(s *server, spec mcpclient.Tool) *tool {
	if strings.TrimSpace(spec.Name) == "" {
		return nil
	}
	hash, err := mcpclient.SchemaHash(spec.InputSchema)
	if err != nil {
		return &tool{server: s, spec: spec, disabled: "invalid input schema: " + err.Error()}
	}
	item := &tool{server: s, spec: spec, hash: hash}
	item.disabled = toolDisableReason(s.cfg, spec.Name, hash)
	if item.disabled != "" {
		return item
	}
	schema, err := compileSchema(spec.InputSchema)
	if err != nil {
		item.disabled = "invalid input schema: " + err.Error()
		return item
	}
	item.schema = schema
	return item
}

func toolDisableReason(cfg PluginConfig, name, hash string) string {
	if !toolPattern.MatchString(name) {
		return "invalid tool name"
	}
	if contains(cfg.Tools.Deny, name) {
		return "denied by config"
	}
	if len(cfg.Tools.Allow) == 0 {
		return "not in allowlist"
	}
	if !contains(cfg.Tools.Allow, name) {
		return "not in allowlist"
	}
	if expected := cfg.SchemaHashes[name]; expected != "" && expected != hash {
		return fmt.Sprintf("schema drift: expected %s, got %s", expected, hash)
	}
	return ""
}

func compileSchema(raw json.RawMessage) (*jsonschema.Schema, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		raw = json.RawMessage(`{"type":"object"}`)
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("input.json", document); err != nil {
		return nil, err
	}
	return compiler.Compile("input.json")
}

// Call invokes a tool by its qualified name (<plugin>.<tool>). Arguments are
// validated against the tool's schema before they reach the plugin.
func (r *Registry) Call(ctx context.Context, qualified string, args json.RawMessage, opts CallOptions) (mcpclient.CallResult, error) {
	item, err := r.lookup(qualified)
	if err != nil {
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}
	s := item.server
	s.mu.Lock()
	state := s.state
	client := s.client
	s.mu.Unlock()
	if state != StateReady || client == nil {
		err := fmt.Errorf("%w: %s is %s", ErrToolUnavailable, s.cfg.ID, state)
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}
	if item.disabled != "" {
		err := fmt.Errorf("%w: %s: %s", ErrToolUnavailable, qualified, item.disabled)
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}
	if s.cfg.Risk == RiskDestructive && !opts.Approved {
		err := fmt.Errorf("%w: %s is destructive", ErrApprovalRequired, qualified)
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}
	if err := channelAllowed(s.cfg.Channels, opts.ChannelID); err != nil {
		err = fmt.Errorf("%w: %s", err, qualified)
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}
	instance, wire, err := parseArguments(args)
	if err != nil {
		err = fmt.Errorf("%w: %v", ErrInvalidArguments, err)
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}
	if item.schema != nil {
		if err := item.schema.Validate(instance); err != nil {
			err = fmt.Errorf("%w: %v", ErrInvalidArguments, err)
			r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
			return mcpclient.CallResult{}, err
		}
	}
	if !s.allowCall(r.opts.Now(), s.cfg.Limits.ratePerMinute()) {
		err := fmt.Errorf("%w: %s allows %d calls per minute", ErrRateLimited, s.cfg.ID, s.cfg.Limits.ratePerMinute())
		r.audit(ctx, opts.Actor, "tool.call", qualified, "denied: "+err.Error())
		return mcpclient.CallResult{}, err
	}

	callCtx, cancel := bounded(ctx, s.cfg.Limits.timeout())
	defer cancel()
	started := r.opts.Now()
	result, callErr := client.CallTool(callCtx, item.spec.Name, wire)
	if callErr != nil && callCtx.Err() != nil {
		// The client may report its own timer firing at the same instant as
		// the call deadline; the caller cares that the budget was exhausted.
		callErr = callCtx.Err()
	}
	duration := r.opts.Now().Sub(started)
	if callErr == nil {
		truncateResult(&result, s.cfg.Limits.maxResultBytes())
	}
	detail := fmt.Sprintf("channel=%s risk=%s args=%s duration_ms=%d",
		orInternal(opts.ChannelID), s.cfg.Risk, shortHash(wire), duration.Milliseconds())
	switch {
	case callErr != nil:
		detail += " outcome=error error=" + publicError(callErr)
		r.audit(ctx, opts.Actor, "tool.call", qualified, detail)
		return mcpclient.CallResult{}, callErr
	case result.IsError:
		detail += " outcome=tool_error"
		r.audit(ctx, opts.Actor, "tool.call", qualified, detail)
		return result, nil
	default:
		detail += fmt.Sprintf(" outcome=ok bytes=%d", resultSize(result))
		r.audit(ctx, opts.Actor, "tool.call", qualified, detail)
		return result, nil
	}
}

func (r *Registry) lookup(qualified string) (*tool, error) {
	r.mu.RLock()
	item := r.tools[qualified]
	r.mu.RUnlock()
	if item == nil {
		return nil, fmt.Errorf("%w: %s", ErrUnknownTool, qualified)
	}
	return item, nil
}

// Tools returns every enabled tool the caller's channel may use. ChannelID is
// empty for console/internal callers, who may use every enabled tool.
func (r *Registry) Tools(channelID string) []ToolInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	result := make([]ToolInfo, 0, len(r.tools))
	for name, item := range r.tools {
		if item.disabled != "" {
			continue
		}
		// Destructive tools stay out of trigger tables until an approval flow
		// exists; an administrator can still inspect them in Snapshot.
		if item.server.cfg.Risk == RiskDestructive {
			continue
		}
		if err := channelAllowed(item.server.cfg.Channels, channelID); err != nil {
			continue
		}
		item.server.mu.Lock()
		state := item.server.state
		item.server.mu.Unlock()
		if state != StateReady {
			continue
		}
		result = append(result, ToolInfo{
			PluginID:      item.server.cfg.ID,
			Name:          item.spec.Name,
			QualifiedName: name,
			Description:   item.spec.Description,
			InputSchema:   item.spec.InputSchema,
			Risk:          item.server.cfg.Risk,
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].QualifiedName < result[j].QualifiedName })
	return result
}

// Snapshot reports every configured server and tool, including disabled tools
// and their reasons. It is safe to encode directly into /api/status.
func (r *Registry) Snapshot() []ServerStatus {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	servers := make([]*server, 0, len(r.servers))
	for _, s := range r.servers {
		servers = append(servers, s)
	}
	r.mu.RUnlock()
	result := make([]ServerStatus, 0, len(servers))
	for _, s := range servers {
		s.mu.Lock()
		status := ServerStatus{
			ID:          s.cfg.ID,
			DisplayName: s.cfg.DisplayName,
			State:       s.state,
			Error:       s.errMsg,
			Risk:        s.cfg.Risk,
			Channels:    append([]string(nil), s.cfg.Channels...),
			StartedAt:   s.startedAt,
		}
		qualifiedPrefix := s.cfg.ID + "."
		items := make([]ToolStatus, 0, len(s.cfg.Tools.Allow))
		s.mu.Unlock()
		r.mu.RLock()
		for name, item := range r.tools {
			if !strings.HasPrefix(name, qualifiedPrefix) || item.server != s {
				continue
			}
			items = append(items, ToolStatus{
				Name:          item.spec.Name,
				QualifiedName: name,
				Description:   item.spec.Description,
				Enabled:       item.disabled == "" && status.State == StateReady,
				Reason:        item.disabled,
				SchemaHash:    item.hash,
			})
		}
		r.mu.RUnlock()
		sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
		status.Tools = items
		result = append(result, status)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

// Shutdown closes every MCP connection and kills the child processes.
func (r *Registry) Shutdown(ctx context.Context) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	servers := make([]*server, 0, len(r.servers))
	for _, s := range r.servers {
		servers = append(servers, s)
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wait sync.WaitGroup
		for _, s := range servers {
			wait.Add(1)
			go func(s *server) {
				defer wait.Done()
				s.mu.Lock()
				client := s.client
				s.client = nil
				if client != nil {
					s.state = StateStopped
				}
				s.mu.Unlock()
				if client != nil {
					_ = client.Close()
				}
			}(s)
		}
		wait.Wait()
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (s *server) setState(state, reason string) {
	s.mu.Lock()
	s.state = state
	s.errMsg = reason
	s.mu.Unlock()
}

func (s *server) fail(err error) {
	s.mu.Lock()
	s.state = StateError
	s.errMsg = publicError(err)
	s.mu.Unlock()
}

func (r *Registry) audit(ctx context.Context, actor, action, subject, detail string) {
	if r.opts.Audit == nil {
		return
	}
	if strings.TrimSpace(actor) == "" {
		actor = "toolregistry"
	}
	r.opts.Audit(ctx, actor, action, subject, detail)
}

func (r *Registry) clientName() string {
	if strings.TrimSpace(r.opts.ClientName) == "" {
		return "relaybot"
	}
	return r.opts.ClientName
}

func (r *Registry) resolveCommand(command []string) []string {
	resolved := append([]string(nil), command...)
	if len(resolved) == 0 {
		return resolved
	}
	if r.baseDir != "" && !filepath.IsAbs(resolved[0]) &&
		strings.ContainsAny(resolved[0], `/\`) {
		resolved[0] = filepath.Join(r.baseDir, resolved[0])
	}
	return resolved
}

func (r *Registry) resolveDir(dir string) string {
	if dir == "" || filepath.IsAbs(dir) || r.baseDir == "" {
		return dir
	}
	return filepath.Join(r.baseDir, dir)
}

func envList(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+env[key])
	}
	return result
}

func enabled(value *bool) bool {
	return value == nil || *value
}

func validatePlugin(cfg *PluginConfig) error {
	if !idPattern.MatchString(cfg.ID) {
		return fmt.Errorf("id %q must match %s", cfg.ID, idPattern)
	}
	transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
	if transport == "" {
		transport = "stdio"
	}
	if transport != "stdio" {
		return fmt.Errorf("transport %q is not supported yet", cfg.Transport)
	}
	cfg.Transport = transport
	if len(cfg.Command) == 0 || strings.TrimSpace(cfg.Command[0]) == "" {
		return errors.New("command is empty")
	}
	risk, err := normalizeRisk(cfg.Risk)
	if err != nil {
		return err
	}
	cfg.Risk = risk
	if cfg.Limits.TimeoutSeconds < 0 || cfg.Limits.TimeoutSeconds > 300 {
		return fmt.Errorf("timeoutSeconds must be between 0 and 300")
	}
	if cfg.Limits.MaxResultBytes < 0 || cfg.Limits.MaxResultBytes > maxResultSize {
		return fmt.Errorf("maxResultBytes must be between 0 and %d", maxResultSize)
	}
	if cfg.Limits.RatePerMinute < 0 || cfg.Limits.RatePerMinute > 600 {
		return fmt.Errorf("ratePerMinute must be between 0 and 600")
	}
	return nil
}

func normalizeRisk(value string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", RiskRead:
		return RiskRead, nil
	case RiskWrite:
		return RiskWrite, nil
	case RiskExternal:
		return RiskExternal, nil
	case RiskDestructive:
		return RiskDestructive, nil
	default:
		return "", fmt.Errorf("unknown risk level %q", value)
	}
}

func (l Limits) timeout() time.Duration {
	seconds := l.TimeoutSeconds
	if seconds <= 0 {
		return defaultTimeout
	}
	if seconds > 300 {
		seconds = 300
	}
	return time.Duration(seconds) * time.Second
}

func (l Limits) maxResultBytes() int64 {
	if l.MaxResultBytes <= 0 {
		return defaultResultSize
	}
	if l.MaxResultBytes > maxResultSize {
		return maxResultSize
	}
	return l.MaxResultBytes
}

func (l Limits) ratePerMinute() int {
	if l.RatePerMinute < 0 {
		return 0
	}
	if l.RatePerMinute > 600 {
		return 600
	}
	return l.RatePerMinute
}

func (s *server) allowCall(now time.Time, limit int) bool {
	if limit <= 0 {
		return true
	}
	s.callMu.Lock()
	defer s.callMu.Unlock()
	cutoff := now.Add(-time.Minute)
	kept := s.calls[:0]
	for _, called := range s.calls {
		if called.After(cutoff) {
			kept = append(kept, called)
		}
	}
	s.calls = kept
	if len(s.calls) >= limit {
		return false
	}
	s.calls = append(s.calls, now)
	return true
}

func channelAllowed(channels []string, channelID string) error {
	if channelID == "" {
		return nil
	}
	for _, allowed := range channels {
		if allowed == channelID {
			return nil
		}
	}
	if len(channels) == 0 {
		return fmt.Errorf("%w: %s is internal-only", ErrChannelDenied, channelID)
	}
	return fmt.Errorf("%w: %s", ErrChannelDenied, channelID)
}

func bounded(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= timeout {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func parseArguments(args json.RawMessage) (any, json.RawMessage, error) {
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 {
		return map[string]any{}, json.RawMessage(`{}`), nil
	}
	if len(trimmed) > maxArguments {
		return nil, nil, fmt.Errorf("arguments exceed %d bytes", maxArguments)
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, nil, errors.New("arguments must be a JSON object")
	}
	return object, json.RawMessage(trimmed), nil
}

func truncateResult(result *mcpclient.CallResult, limit int64) {
	if result == nil || limit <= 0 {
		return
	}
	var total int64
	kept := result.Content[:0]
	for _, item := range result.Content {
		size := int64(len(item.Text) + len(item.Data) + len(item.URI) + len(item.Name))
		if total+size <= limit {
			total += size
			kept = append(kept, item)
			continue
		}
		if item.Type == "text" {
			remaining := limit - total
			if remaining > 0 {
				item.Text = truncateUTF8(item.Text, remaining)
				total += int64(len(item.Text))
				kept = append(kept, item)
			}
		}
		result.Truncated = true
	}
	result.Content = kept
	if remaining := limit - total; len(result.StructuredContent) > 0 && int64(len(result.StructuredContent)) > remaining {
		result.StructuredContent = nil
		result.Truncated = true
	}
}

func truncateUTF8(value string, limit int64) string {
	if int64(len(value)) <= limit {
		return value
	}
	cut := value[:limit]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

func resultSize(result mcpclient.CallResult) int64 {
	var total int64
	for _, item := range result.Content {
		total += int64(len(item.Text) + len(item.Data) + len(item.URI) + len(item.Name))
	}
	total += int64(len(result.StructuredContent))
	return total
}

func shortHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:6])
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func orInternal(channelID string) string {
	if strings.TrimSpace(channelID) == "" {
		return "internal"
	}
	return channelID
}

func publicError(err error) string {
	if err == nil {
		return ""
	}
	text := strings.TrimSpace(err.Error())
	if len(text) > 300 {
		text = text[:300]
	}
	return text
}
