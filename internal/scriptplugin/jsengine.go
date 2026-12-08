package scriptplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/dop251/goja"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// jsEngine is the goja-backed script engine.
type jsEngine struct{}

func (jsEngine) Name() string { return JSEngine }

func (jsEngine) Load(source []byte, options ProgramOptions) (Program, error) {
	compiled, err := goja.Compile("plugin.js", string(source), false)
	if err != nil {
		return nil, fmt.Errorf("script: compile: %w", err)
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	network, err := ParseNetworkPolicy(options.Permissions.Network)
	if err != nil {
		return nil, err
	}
	httpClient := options.HTTPClient
	if httpClient == nil {
		// Sandboxed requests must not be routed through an environment proxy,
		// which would bypass the host allowlist's address checks.
		transport := &http.Transport{Proxy: nil}
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = base.Clone()
			transport.Proxy = nil
		}
		httpClient = &http.Client{Transport: transport}
	}
	program := &jsProgram{
		compiled:    compiled,
		options:     options,
		timeout:     clampTimeout(options.Limits),
		maxResponse: responseLimit(options.Limits),
		queueDepth:  queueDepth(options.QueueDepth),
		network:     network,
		httpClient:  httpClient,
		logger:      options.Logger,
		config:      json.RawMessage(`{}`),
		queue:       make(chan jsJob, queueDepth(options.QueueDepth)),
		stopped:     make(chan struct{}),
		workerDone:  make(chan struct{}),
	}
	if options.Permissions.Storage {
		store, err := newStorage(options.DataDir, options.StorageQuotaBytes)
		if err != nil {
			return nil, err
		}
		program.storage = store
	}
	if err := program.reload(); err != nil {
		return nil, err
	}
	go program.worker()
	return program, nil
}

type jsProgram struct {
	compiled    *goja.Program
	options     ProgramOptions
	timeout     time.Duration
	maxResponse int
	queueDepth  int
	network     NetworkPolicy
	httpClient  *http.Client
	logger      *slog.Logger
	storage     *storage

	queue      chan jsJob
	stopped    chan struct{}
	stopOnce   sync.Once
	workerDone chan struct{}

	mu     sync.Mutex
	config json.RawMessage

	// Everything below is owned by the worker goroutine.
	vm           *goja.Runtime
	handlers     map[string]goja.Callable
	reloadNeeded bool
}

type jsJob struct {
	ctx    context.Context
	action func(*goja.Runtime, context.Context) (any, error)
	result chan jsResult
}

type jsResult struct {
	value any
	err   error
}

func (p *jsProgram) submit(ctx context.Context, action func(*goja.Runtime, context.Context) (any, error)) (any, error) {
	job := jsJob{ctx: ctx, action: action, result: make(chan jsResult, 1)}
	select {
	case p.queue <- job:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-p.stopped:
		return nil, ErrStopped
	}
	select {
	case result := <-job.result:
		return result.value, result.err
	case <-p.stopped:
		return nil, ErrStopped
	case <-ctx.Done():
		// The worker still owns the runtime, so wait for it to unwind. The
		// invocation timeout or cancellation interrupts the script.
		select {
		case result := <-job.result:
			return result.value, result.err
		case <-p.stopped:
			return nil, ErrStopped
		}
	}
}

func (p *jsProgram) worker() {
	defer close(p.workerDone)
	for {
		select {
		case <-p.stopped:
			return
		case job := <-p.queue:
			value, err := p.execute(job)
			job.result <- jsResult{value: value, err: err}
		}
	}
}

func (p *jsProgram) execute(job jsJob) (value any, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			value = nil
			err = fmt.Errorf("script panic: %v", recovered)
			p.reloadNeeded = true
		}
	}()
	if p.vm == nil || p.reloadNeeded {
		if err := p.reload(); err != nil {
			return nil, err
		}
	}
	callCtx, cancel := context.WithTimeout(job.ctx, p.timeout)
	defer cancel()
	value, err = p.runInterruptible(callCtx, func() (any, error) {
		return job.action(p.vm, callCtx)
	})
	if err != nil && (errors.Is(err, ErrTimeout) || errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)) {
		// An interrupted JS execution may have left the VM in an arbitrary
		// state. Recreate it before the next invocation.
		p.reloadNeeded = true
	}
	return value, err
}

// runInterruptible runs one JS action with a context-bound interrupt. Goja only
// observes the interrupt inside JavaScript; host calls receive the same context
// so blocking Go work is cancelled too.
func (p *jsProgram) runInterruptible(ctx context.Context, action func() (any, error)) (any, error) {
	var mu sync.Mutex
	finished := false
	done := make(chan struct{})
	defer close(done)
	defer func() {
		mu.Lock()
		finished = true
		p.vm.ClearInterrupt()
		mu.Unlock()
	}()
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
			mu.Lock()
			if !finished {
				p.vm.Interrupt(ctx.Err())
			}
			mu.Unlock()
		}
	}()
	value, err := action()
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: exceeded %s", ErrTimeout, p.timeout)
		}
		return nil, ctxErr
	}
	if err != nil {
		var interrupted *goja.InterruptedError
		if errors.As(err, &interrupted) {
			return nil, fmt.Errorf("%w: exceeded %s", ErrTimeout, p.timeout)
		}
	}
	return value, err
}

// reload recreates the VM from the compiled source. It runs only on the worker
// goroutine, so the script's top-level state is never touched concurrently.
func (p *jsProgram) reload() error {
	vm := goja.New()
	relaybot := vm.NewObject()
	// relaybot.engine names the sandbox engine. relaybot.version is the same
	// value kept as a deprecated alias for one milestone so scripts written
	// against the old name keep working; remove it in the next milestone.
	if err := relaybot.Set("engine", JSEngine); err != nil {
		return err
	}
	if err := relaybot.Set("version", JSEngine); err != nil {
		return err
	}
	if err := vm.Set("relaybot", relaybot); err != nil {
		return err
	}
	// Top-level code can loop forever too. Give it the same interruptible
	// timeout as an invocation, including on the reload performed after an
	// interrupted invocation.
	p.vm = vm
	runCtx, cancel := context.WithTimeout(context.Background(), p.timeout)
	_, err := p.runInterruptible(runCtx, func() (any, error) {
		_, err := vm.RunProgram(p.compiled)
		return nil, err
	})
	cancel()
	if err != nil {
		if errors.Is(err, ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("script: top-level execution: %w", err)
		}
		return fmt.Errorf("script: run: %w", err)
	}
	handlers := make(map[string]goja.Callable)
	for _, name := range []string{"onMessage", "onRecall", "onTool", "onConfig"} {
		value := relaybot.Get(name)
		if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
			continue
		}
		fn, ok := goja.AssertFunction(value)
		if !ok {
			return fmt.Errorf("script: relaybot.%s is not a function", name)
		}
		handlers[name] = fn
	}
	p.handlers = handlers
	// A timed-out invocation loses top-level state; replay the last settings so
	// a script that stores configuration in globals recovers with it.
	if fn, ok := handlers["onConfig"]; ok {
		config := p.currentConfig()
		if len(config) > 0 && string(config) != "{}" {
			if value, err := jsonValue(vm, config); err == nil {
				callCtx, cancel := context.WithTimeout(context.Background(), p.timeout)
				_, replayErr := p.runInterruptible(callCtx, func() (any, error) {
					_, err := fn(goja.Undefined(), value)
					return nil, err
				})
				cancel()
				if replayErr != nil &&
					(errors.Is(replayErr, ErrTimeout) || errors.Is(replayErr, context.DeadlineExceeded)) {
					p.reloadNeeded = true
					return fmt.Errorf("script: onConfig replay: %w", replayErr)
				}
			}
		}
	}
	p.reloadNeeded = false
	return nil
}

func (p *jsProgram) currentConfig() json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append(json.RawMessage(nil), p.config...)
}

func (p *jsProgram) Config() json.RawMessage {
	return p.currentConfig()
}

func (p *jsProgram) Invoke(ctx context.Context, invocation protocol.Invocation) (protocol.InvocationResult, error) {
	value, err := p.submit(ctx, func(vm *goja.Runtime, callCtx context.Context) (any, error) {
		name := "onMessage"
		if invocation.Kind == protocol.InvokeRecall {
			name = "onRecall"
		}
		fn, ok := p.handlers[name]
		if !ok && name == "onRecall" {
			fn, ok = p.handlers["onMessage"]
		}
		if !ok {
			if name == "onRecall" {
				return protocol.InvocationResult{}, nil
			}
			return nil, fmt.Errorf("%w: relaybot.onMessage", channel.ErrUnsupported)
		}
		ctxValue, err := p.contextObject(vm, callCtx, &invocation)
		if err != nil {
			return nil, err
		}
		result, err := fn(goja.Undefined(), ctxValue)
		if err != nil {
			return nil, scriptError(err)
		}
		return p.invocationResult(vm, result)
	})
	if err != nil {
		return protocol.InvocationResult{}, err
	}
	result, ok := value.(protocol.InvocationResult)
	if !ok {
		if value == nil {
			return protocol.InvocationResult{}, nil
		}
		return protocol.InvocationResult{}, fmt.Errorf("script: unexpected invocation result %T", value)
	}
	return result, nil
}

func (p *jsProgram) CallTool(ctx context.Context, name string, arguments json.RawMessage) (protocol.ToolResult, error) {
	value, err := p.submit(ctx, func(vm *goja.Runtime, callCtx context.Context) (any, error) {
		fn, ok := p.handlers["onTool"]
		if !ok {
			return nil, fmt.Errorf("%w: relaybot.onTool", channel.ErrUnsupported)
		}
		ctxValue, err := p.contextObject(vm, callCtx, nil)
		if err != nil {
			return nil, err
		}
		args := goja.Undefined()
		if len(arguments) > 0 {
			args, err = jsonValue(vm, arguments)
			if err != nil {
				return nil, err
			}
		}
		result, err := fn(goja.Undefined(), vm.ToValue(name), args, ctxValue)
		if err != nil {
			return nil, scriptError(err)
		}
		return p.toolResult(vm, result)
	})
	if err != nil {
		return protocol.ToolResult{}, err
	}
	result, ok := value.(protocol.ToolResult)
	if !ok {
		if value == nil {
			return protocol.ToolResult{}, nil
		}
		return protocol.ToolResult{}, fmt.Errorf("script: unexpected tool result %T", value)
	}
	return result, nil
}

func (p *jsProgram) Configure(ctx context.Context, settings json.RawMessage) error {
	if len(settings) == 0 {
		settings = json.RawMessage(`{}`)
	}
	if !json.Valid(settings) {
		return errors.New("script: settings are not valid JSON")
	}
	_, err := p.submit(ctx, func(vm *goja.Runtime, callCtx context.Context) (any, error) {
		p.mu.Lock()
		p.config = append(json.RawMessage(nil), settings...)
		p.mu.Unlock()
		fn, ok := p.handlers["onConfig"]
		if !ok {
			return nil, nil
		}
		value, err := jsonValue(vm, settings)
		if err != nil {
			return nil, err
		}
		if _, err := fn(goja.Undefined(), value); err != nil {
			return nil, scriptError(err)
		}
		return nil, nil
	})
	return err
}

func (p *jsProgram) Close(ctx context.Context) error {
	p.stopOnce.Do(func() { close(p.stopped) })
	select {
	case <-p.workerDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func scriptError(err error) error {
	var exception *goja.Exception
	if errors.As(err, &exception) {
		return fmt.Errorf("script: %s", exception.Error())
	}
	return err
}

func (p *jsProgram) invocationResult(vm *goja.Runtime, value goja.Value) (protocol.InvocationResult, error) {
	raw, present, err := exportJSON(value)
	if err != nil {
		return protocol.InvocationResult{}, err
	}
	if !present || len(raw) == 0 || string(raw) == "null" {
		return protocol.InvocationResult{}, nil
	}
	if len(raw) > p.maxResponse {
		return protocol.InvocationResult{}, fmt.Errorf("script: response exceeds %d bytes", p.maxResponse)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return protocol.InvocationResult{}, err
	}
	result := protocol.InvocationResult{}
	switch typed := decoded.(type) {
	case string:
		reply, err := outboundFromSegments(textSegments(typed))
		if err != nil {
			return protocol.InvocationResult{}, err
		}
		result.Reply = reply
	case []any:
		segments, err := segmentsFromAny(typed)
		if err != nil {
			return protocol.InvocationResult{}, err
		}
		reply, err := outboundFromSegments(segments)
		if err != nil {
			return protocol.InvocationResult{}, err
		}
		result.Reply = reply
	case map[string]any:
		if reply, ok := typed["reply"]; ok && reply != nil {
			encoded, err := json.Marshal(reply)
			if err != nil {
				return protocol.InvocationResult{}, err
			}
			var outbound protocol.Outbound
			if err := json.Unmarshal(encoded, &outbound); err != nil {
				return protocol.InvocationResult{}, err
			}
			result.Reply = &outbound
		} else if _, ok := typed["segments"]; ok {
			encoded, err := json.Marshal(typed)
			if err != nil {
				return protocol.InvocationResult{}, err
			}
			var outbound protocol.Outbound
			if err := json.Unmarshal(encoded, &outbound); err != nil {
				return protocol.InvocationResult{}, err
			}
			result.Reply = &outbound
		}
		if data, ok := typed["data"]; ok {
			encoded, err := json.Marshal(data)
			if err != nil {
				return protocol.InvocationResult{}, err
			}
			result.Data = encoded
		}
		if result.Reply == nil && result.Data == nil {
			result.Data = raw
		}
	default:
		result.Data = raw
	}
	return result, nil
}

func (p *jsProgram) toolResult(vm *goja.Runtime, value goja.Value) (protocol.ToolResult, error) {
	raw, present, err := exportJSON(value)
	if err != nil {
		return protocol.ToolResult{}, err
	}
	if !present || len(raw) == 0 || string(raw) == "null" {
		return protocol.ToolResult{}, nil
	}
	if len(raw) > p.maxResponse {
		return protocol.ToolResult{}, fmt.Errorf("script: tool response exceeds %d bytes", p.maxResponse)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return protocol.ToolResult{}, err
	}
	result := protocol.ToolResult{}
	switch typed := decoded.(type) {
	case string:
		result.Content = textSegments(typed)
	case []any:
		segments, err := segmentsFromAny(typed)
		if err != nil {
			return protocol.ToolResult{}, err
		}
		result.Content = segments
	case map[string]any:
		if content, ok := typed["content"]; ok && content != nil {
			switch value := content.(type) {
			case string:
				result.Content = textSegments(value)
			case []any:
				segments, err := segmentsFromAny(value)
				if err != nil {
					return protocol.ToolResult{}, err
				}
				result.Content = segments
			default:
				return protocol.ToolResult{}, errors.New("script: tool content must be text or segments")
			}
		}
		if structured, ok := typed["structured"]; ok {
			encoded, err := json.Marshal(structured)
			if err != nil {
				return protocol.ToolResult{}, err
			}
			result.Structured = encoded
		}
		if result.Content == nil && result.Structured == nil {
			result.Structured = raw
		}
	default:
		result.Structured = raw
	}
	return result, nil
}

func outboundFromSegments(segments []protocol.Segment) (*protocol.Outbound, error) {
	return &protocol.Outbound{Segments: segments}, nil
}

func textSegments(text string) []protocol.Segment {
	return []protocol.Segment{{Type: "text", Text: text}}
}

func segmentsFromAny(value []any) ([]protocol.Segment, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var segments []protocol.Segment
	if err := json.Unmarshal(encoded, &segments); err != nil {
		return nil, fmt.Errorf("script: invalid segments: %w", err)
	}
	return segments, nil
}
