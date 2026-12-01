// Package mcpclient speaks the Model Context Protocol over a byte stream.
// RelayBot uses it as an MCP client: it starts a local tool server, performs
// the initialize handshake, lists tools and calls them.
//
// Only the client side of the protocol is implemented. Server-initiated
// requests that RelayBot does not advertise (sampling, elicitation, roots) are
// answered with "method not found" instead of being guessed at.
package mcpclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"relaybot/internal/process"
)

// ProtocolVersion is the MCP revision RelayBot offers during initialize.
// Servers may answer with an older supported revision; anything else is
// rejected rather than silently downgraded.
const ProtocolVersion = "2025-06-18"

// supportedVersions are the MCP revisions this client knows how to read. A
// server answering with one of them is accepted; the negotiated value is
// reported on the Client.
var supportedVersions = map[string]bool{
	"2024-11-05": true,
	"2025-03-26": true,
	"2025-06-18": true,
	"2025-11-25": true,
}

const (
	defaultTimeout   = 30 * time.Second
	maxMessageBytes  = 16 << 20
	startupGraceTime = 2 * time.Second
)

// Options configures one client connection.
type Options struct {
	Name    string
	Version string
	Logger  *slog.Logger
	// Timeout bounds a single request when the caller's context has no
	// deadline. Zero means defaultTimeout.
	Timeout time.Duration
}

// Process describes a local stdio MCP server to launch.
type Process struct {
	Command     []string
	Dir         string
	Env         []string
	MemoryLimit uint64
}

// ServerInfo is the identity the server reports during initialize.
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// Tool is one entry from tools/list. InputSchema is kept raw so callers can
// hash, validate and forward it without reshaping the server's schema.
type Tool struct {
	Name         string          `json:"name"`
	Title        string          `json:"title,omitempty"`
	Description  string          `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"inputSchema,omitempty"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Annotations  json.RawMessage `json:"annotations,omitempty"`
}

// Content is one item of a tools/call result. Data holds base64 for image,
// audio and blob resources; relaybot never sends it to a model verbatim.
type Content struct {
	Type     string          `json:"type"`
	Text     string          `json:"text,omitempty"`
	Data     string          `json:"data,omitempty"`
	MIMEType string          `json:"mimeType,omitempty"`
	URI      string          `json:"uri,omitempty"`
	Name     string          `json:"name,omitempty"`
	Resource json.RawMessage `json:"resource,omitempty"`
}

// CallResult is the result of tools/call. Truncated is set by the tool
// registry when it had to drop content to respect the configured size limit.
type CallResult struct {
	Content           []Content       `json:"content,omitempty"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
	Truncated         bool            `json:"-"`
}

// RPCError is a JSON-RPC error returned by the server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string {
	if e == nil {
		return "mcp: rpc error"
	}
	if len(e.Data) > 0 {
		return fmt.Sprintf("mcp: %s (%d): %s", e.Message, e.Code, string(e.Data))
	}
	return fmt.Sprintf("mcp: %s (%d)", e.Message, e.Code)
}

// ErrClosed reports that the connection is no longer usable.
var ErrClosed = errors.New("mcp: connection closed")

// Client is one initialized MCP connection. It is safe for concurrent calls.
type Client struct {
	rw     io.ReadWriteCloser
	opts   Options
	logger *slog.Logger

	writeMu sync.Mutex

	mu       sync.Mutex
	pending  map[uint64]chan *response
	nextID   uint64
	closed   bool
	readDone chan struct{}
	readErr  error

	server    ServerInfo
	protocol  string
	closeOnce sync.Once
	proc      *processState
}

type processState struct {
	cmd  *exec.Cmd
	job  *process.Job
	done chan struct{}
}

type response struct {
	err    error
	result json.RawMessage
	rpc    *RPCError
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// Launch starts a local MCP server and completes the initialize handshake.
// The child runs as a managed process: closing the client kills it and any
// descendants.
func Launch(ctx context.Context, spec Process, opts Options) (*Client, error) {
	if len(spec.Command) == 0 || strings.TrimSpace(spec.Command[0]) == "" {
		return nil, errors.New("mcp: empty command")
	}
	opts = withDefaults(opts)
	cmd := exec.Command(spec.Command[0], spec.Command[1:]...)
	cmd.Dir = spec.Dir
	cmd.Env = mergedEnvironment(spec.Env)
	process.ConfigureSuspendedHidden(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp: stderr pipe: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %q: %w", spec.Command[0], err)
	}
	job, err := process.NewJob(spec.MemoryLimit)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	if err := job.Assign(cmd.Process.Pid); err != nil {
		_ = job.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	if err := process.ResumeThreads(cmd.Process.Pid); err != nil {
		_ = job.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("mcp: resume %q: %w", spec.Command[0], err)
	}
	proc := &processState{cmd: cmd, job: job, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(proc.done)
	}()
	go drainStderr(stderr, opts.Logger, cmd.Process.Pid)

	client := newClient(stdioStream{Reader: stdout, Writer: stdin, close: func() error {
		_ = stdout.Close()
		return stdin.Close()
	}}, opts)
	client.proc = proc
	client.startReader()
	if err := client.initialize(ctx); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

// Dial attaches the client to an existing byte stream and completes the
// initialize handshake. It is used by tests and by future transports that
// already own a connection.
func Dial(ctx context.Context, rw io.ReadWriteCloser, opts Options) (*Client, error) {
	if rw == nil {
		return nil, errors.New("mcp: nil stream")
	}
	client := newClient(rw, withDefaults(opts))
	client.startReader()
	if err := client.initialize(ctx); err != nil {
		_ = client.Close()
		return nil, err
	}
	return client, nil
}

func newClient(rw io.ReadWriteCloser, opts Options) *Client {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		rw:       rw,
		opts:     opts,
		logger:   logger.With("component", "mcpclient"),
		pending:  make(map[uint64]chan *response),
		readDone: make(chan struct{}),
	}
}

func withDefaults(opts Options) Options {
	if strings.TrimSpace(opts.Name) == "" {
		opts.Name = "relaybot"
	}
	if strings.TrimSpace(opts.Version) == "" {
		opts.Version = "dev"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	return opts
}

// ServerInfo returns the identity reported during initialize.
func (c *Client) ServerInfo() ServerInfo { return c.server }

// ProtocolVersion returns the revision the server negotiated. It is empty
// before initialize completes.
func (c *Client) ProtocolVersion() string { return c.protocol }

// Done closes when the connection can no longer carry messages, either because
// the server exited or because the client was closed. Callers use it to mark a
// registry entry unhealthy.
func (c *Client) Done() <-chan struct{} { return c.readDone }

func (c *Client) initialize(ctx context.Context) error {
	params := map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]string{
			"name":    c.opts.Name,
			"version": c.opts.Version,
		},
	}
	var result struct {
		ProtocolVersion string          `json:"protocolVersion"`
		Capabilities    json.RawMessage `json:"capabilities,omitempty"`
		ServerInfo      ServerInfo      `json:"serverInfo"`
		Instructions    string          `json:"instructions,omitempty"`
	}
	if err := c.call(ctx, "initialize", params, &result); err != nil {
		return fmt.Errorf("mcp: initialize: %w", err)
	}
	if !supportedVersions[result.ProtocolVersion] {
		return fmt.Errorf("mcp: server negotiated unsupported protocol version %q", result.ProtocolVersion)
	}
	c.protocol = result.ProtocolVersion
	c.server = result.ServerInfo
	if err := c.notify("notifications/initialized", nil); err != nil {
		return fmt.Errorf("mcp: initialized notification: %w", err)
	}
	return nil
}

// ListTools returns every tool the server exposes, following pagination.
func (c *Client) ListTools(ctx context.Context) ([]Tool, error) {
	var tools []Tool
	cursor := ""
	for page := 0; page < 20; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		var result struct {
			Tools      []Tool `json:"tools"`
			NextCursor string `json:"nextCursor,omitempty"`
		}
		if err := c.call(ctx, "tools/list", params, &result); err != nil {
			return nil, err
		}
		tools = append(tools, result.Tools...)
		if result.NextCursor == "" {
			return tools, nil
		}
		cursor = result.NextCursor
	}
	return nil, errors.New("mcp: tools/list pagination exceeded 20 pages")
}

// CallTool invokes one tool. arguments must be a JSON object; callers are
// responsible for validating it against the tool schema first.
func (c *Client) CallTool(ctx context.Context, name string, arguments json.RawMessage) (CallResult, error) {
	if strings.TrimSpace(name) == "" {
		return CallResult{}, errors.New("mcp: empty tool name")
	}
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	var result CallResult
	if err := c.call(ctx, "tools/call", map[string]any{
		"name":      name,
		"arguments": arguments,
	}, &result); err != nil {
		return CallResult{}, err
	}
	return result, nil
}

// Ping verifies that the server is still responsive.
func (c *Client) Ping(ctx context.Context) error {
	return c.call(ctx, "ping", map[string]any{}, nil)
}

// Close shuts the connection down and kills the managed process, if any.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		pending := c.pending
		c.pending = make(map[uint64]chan *response)
		c.mu.Unlock()
		for _, waiter := range pending {
			select {
			case waiter <- &response{err: ErrClosed}:
			default:
			}
		}
		_ = c.rw.Close()
		if c.proc != nil {
			_ = c.proc.job.Close()
			if c.proc.cmd.Process != nil {
				_ = c.proc.cmd.Process.Kill()
			}
			select {
			case <-c.proc.done:
			case <-time.After(startupGraceTime):
			}
		}
		select {
		case <-c.readDone:
		case <-time.After(time.Second):
		}
	})
	return nil
}

func (c *Client) call(ctx context.Context, method string, params any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id, waiter, ok := c.reserve()
	if !ok {
		return ErrClosed
	}
	request := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := c.write(request); err != nil {
		c.dropPending(id)
		return err
	}
	timeout := c.opts.Timeout
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		c.dropPending(id)
		c.cancel(id, ctx.Err().Error())
		return ctx.Err()
	case <-c.readDone:
		c.dropPending(id)
		return ErrClosed
	case <-timer.C:
		c.dropPending(id)
		c.cancel(id, "timeout")
		return fmt.Errorf("mcp: %s timed out after %s", method, timeout)
	case result := <-waiter:
		if result.err != nil {
			return result.err
		}
		if result.rpc != nil {
			return result.rpc
		}
		if out != nil && len(result.result) > 0 {
			if err := json.Unmarshal(result.result, out); err != nil {
				return fmt.Errorf("mcp: decode %s result: %w", method, err)
			}
		}
		return nil
	}
}

// reserve allocates the request id and its response channel in one critical
// section, so a fast server reply can never arrive before the waiter exists.
func (c *Client) reserve() (uint64, chan *response, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, nil, false
	}
	c.nextID++
	waiter := make(chan *response, 1)
	c.pending[c.nextID] = waiter
	return c.nextID, waiter, true
}

func (c *Client) dropPending(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) startReader() {
	go c.readLoop()
}

func (c *Client) readLoop() {
	defer close(c.readDone)
	decoder := json.NewDecoder(bufio.NewReader(c.rw))
	decoder.UseNumber()
	for {
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			c.failAll(fmt.Errorf("mcp: read: %w", err))
			return
		}
		if len(raw) > maxMessageBytes {
			c.failAll(fmt.Errorf("mcp: message exceeds %d bytes", maxMessageBytes))
			return
		}
		c.handle(raw)
	}
}

func (c *Client) handle(raw json.RawMessage) {
	var msg message
	if err := json.Unmarshal(raw, &msg); err != nil {
		c.logger.Warn("drop malformed MCP message", "error", err)
		return
	}
	hasID := len(msg.ID) > 0 && string(msg.ID) != "null"
	switch {
	case msg.Method != "" && hasID:
		c.answerServerRequest(msg)
	case msg.Method != "":
		c.logger.Debug("MCP notification", "method", msg.Method)
	case hasID:
		id, err := parseID(msg.ID)
		if err != nil {
			c.logger.Warn("drop MCP response with invalid id", "error", err)
			return
		}
		c.mu.Lock()
		waiter := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if waiter == nil {
			return
		}
		select {
		case waiter <- &response{result: msg.Result, rpc: msg.Error}:
		default:
		}
	default:
		c.logger.Debug("drop MCP message without id or method")
	}
}

func (c *Client) answerServerRequest(msg message) {
	// Root, sampling and elicitation are not advertised in client
	// capabilities, so a compliant server never asks. Answer anyway instead of
	// leaving a request hanging.
	if msg.Method == "ping" {
		_ = c.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      msg.ID,
			"result":  map[string]any{},
		})
		return
	}
	_ = c.write(map[string]any{
		"jsonrpc": "2.0",
		"id":      msg.ID,
		"error":   &RPCError{Code: -32601, Message: "method not found"},
	})
	c.logger.Debug("refused MCP server request", "method", msg.Method)
}

func (c *Client) notify(method string, params any) error {
	return c.write(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	})
}

func (c *Client) cancel(id uint64, reason string) {
	_ = c.notify("notifications/cancelled", map[string]any{
		"requestId": id,
		"reason":    reason,
	})
}

func (c *Client) write(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("mcp: encode message: %w", err)
	}
	if len(data) > maxMessageBytes {
		return fmt.Errorf("mcp: outbound message exceeds %d bytes", maxMessageBytes)
	}
	data = append(data, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrClosed
	}
	if _, err := c.rw.Write(data); err != nil {
		c.failAll(fmt.Errorf("mcp: write: %w", err))
		return err
	}
	return nil
}

func (c *Client) failAll(err error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.readErr = err
	pending := c.pending
	c.pending = make(map[uint64]chan *response)
	c.mu.Unlock()
	for _, waiter := range pending {
		select {
		case waiter <- &response{err: err}:
		default:
		}
	}
}

func parseID(raw json.RawMessage) (uint64, error) {
	var number json.Number
	if err := json.Unmarshal(raw, &number); err == nil {
		return strconv.ParseUint(number.String(), 10, 64)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return strconv.ParseUint(text, 10, 64)
	}
	return 0, fmt.Errorf("id %s is not numeric", string(raw))
}

func mergedEnvironment(extra []string) []string {
	base := os.Environ()
	if len(extra) == 0 {
		return base
	}
	overrides := make(map[string]string, len(extra))
	order := make([]string, 0, len(extra))
	for _, entry := range extra {
		key, value, found := strings.Cut(entry, "=")
		if !found || key == "" {
			continue
		}
		if _, exists := overrides[key]; !exists {
			order = append(order, key)
		}
		overrides[key] = value
	}
	result := make([]string, 0, len(base)+len(order))
	for _, entry := range base {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[key]; replaced {
			continue
		}
		result = append(result, entry)
	}
	for _, key := range order {
		result = append(result, key+"="+overrides[key])
	}
	return result
}

func drainStderr(stderr io.Reader, logger *slog.Logger, pid int) {
	buffered := bufio.NewReader(stderr)
	for {
		line, err := buffered.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			logger.Debug("MCP server stderr", "pid", pid, "line", line)
		}
		if err != nil {
			return
		}
	}
}

// SchemaHash returns a stable sha256 over a tool's input schema. Schemas that
// differ only in object key order produce the same hash, so a harmless JSON
// reformat does not look like schema drift.
func SchemaHash(schema json.RawMessage) (string, error) {
	if len(strings.TrimSpace(string(schema))) == 0 {
		schema = json.RawMessage(`{"type":"object"}`)
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(schema))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return "", fmt.Errorf("decode schema: %w", err)
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("canonicalize schema: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

type stdioStream struct {
	io.Reader
	io.Writer
	close func() error
}

func (s stdioStream) Close() error { return s.close() }
