package devbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"

	"relaybot/adapters/golemplugin/abi"
	"relaybot/adapters/golemplugin/devbridge/protocol"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/router"
	"relaybot/internal/security"
	"relaybot/internal/store"
)

const (
	defaultHeartbeat    = 15 * time.Second
	defaultPendingTTL   = 15 * time.Second
	defaultMaxSessions  = 16
	minInvokeTimeout    = time.Second
	maxInvokeTimeout    = 5 * time.Minute
	maxSessionHostLabel = 120
	maxMediaBytes       = 20 << 20
)

// SessionInfo is the immutable snapshot exposed to the host and admin panel.
type SessionInfo struct {
	ID             string
	PluginID       string
	Name           string
	Version        string
	HostLabel      string
	PID            int
	DescriptorJSON string
	Descriptor     plugin.Descriptor
	Spec           domain.PluginSpec
	Capabilities   []pluginabi.CapabilitySpec
	StartedAt      time.Time
	AttachedAt     time.Time
	LastActivity   time.Time
	RemoteAddr     string
}

// HostCalls is the host capability surface used by an attached session.
type HostCalls interface {
	SendText(ctx context.Context, pluginID, target, text string, mentions []string) (*message.SendResult, error)
	SendMedia(ctx context.Context, pluginID, target string, data []byte, name string) (*message.SendResult, error)
	Download(ctx context.Context, pluginID string, source *message.Message) ([]byte, string, error)
}

// Options configures a Registry.
type Options struct {
	Allowlist      []string
	Conflict       func(ctx context.Context, pluginID string) (string, error)
	OnReserve      func(info SessionInfo) error
	OnRelease      func(info SessionInfo)
	HostCalls      HostCalls
	Audit          func(action, subject, detail string)
	Logger         *slog.Logger
	Heartbeat      time.Duration
	PendingTTL     time.Duration
	MaxInlineBytes int
	MaxSessions    int
}

// Registry keeps development-host sessions in memory only.
type Registry struct {
	opts Options

	registerMu sync.Mutex
	mu         sync.Mutex
	sessions   map[string]*session
	byPlugin   map[string]*session
	closed     bool
}

type session struct {
	info      SessionInfo
	attached  bool
	stream    *streamWriter
	done      chan struct{}
	pending   map[string]*waiter
	sem       chan struct{}
	createdAt time.Time
	lastSeen  time.Time
	timer     *time.Timer
	closed    bool
}

type waiter struct {
	kind string
	ch   chan protocol.ResultRequest
}

// NewRegistry creates an empty registry with safe defaults.
func NewRegistry(options Options) *Registry {
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.Heartbeat <= 0 {
		options.Heartbeat = defaultHeartbeat
	}
	if options.PendingTTL <= 0 {
		options.PendingTTL = defaultPendingTTL
	}
	if options.MaxInlineBytes <= 0 {
		options.MaxInlineBytes = capability.MaxInlineSize
	}
	if options.MaxSessions <= 0 {
		options.MaxSessions = defaultMaxSessions
	}
	return &Registry{
		opts:     options,
		sessions: make(map[string]*session),
		byPlugin: make(map[string]*session),
	}
}

// Register validates a descriptor and reserves a new session.
func (r *Registry) Register(ctx context.Context, request protocol.RegisterRequest, remoteAddr string) (protocol.RegisterResponse, *BridgeError) {
	r.registerMu.Lock()
	defer r.registerMu.Unlock()

	var response protocol.RegisterResponse
	if request.V != protocol.Version {
		return response, errBadRequest("unsupported_version", fmt.Sprintf("unsupported protocol version %d", request.V))
	}
	pluginID := strings.TrimSpace(request.PluginID)
	if !protocol.ValidPluginID(pluginID) {
		return response, errBadRequest("invalid_plugin_id", "plugin_id is invalid")
	}
	if len(r.opts.Allowlist) > 0 && !allowlisted(r.opts.Allowlist, pluginID) {
		return response, errForbidden("not_allowlisted", fmt.Sprintf("plugin %s is not in RELAYBOT_DEV_PLUGINS", pluginID))
	}
	descriptor, err := protocol.DescriptorFromJSON(request.Descriptor)
	if err != nil {
		return response, errBadRequest("invalid_descriptor", err.Error())
	}
	if descriptor.Metadata.ID != pluginID {
		return response, errBadRequest("plugin_id_mismatch", fmt.Sprintf("descriptor id %q does not match plugin_id %q", descriptor.Metadata.ID, pluginID))
	}
	if r.opts.Conflict != nil {
		reason, conflictErr := r.opts.Conflict(ctx, pluginID)
		if conflictErr != nil {
			return response, &BridgeError{Status: http.StatusInternalServerError, Code: "conflict_check_failed", Message: conflictErr.Error()}
		}
		if strings.TrimSpace(reason) != "" {
			return response, errConflict("plugin_running_locally", reason, false)
		}
	}

	accepted, ignored, capsErr := classifyCapabilities(descriptor.Capabilities)
	if capsErr != nil {
		return response, capsErr
	}
	descriptorJSON, err := normalizeDescriptor(descriptor)
	if err != nil {
		return response, errBadRequest("invalid_descriptor", err.Error())
	}
	name := strings.TrimSpace(descriptor.Metadata.Name)
	if name == "" {
		name = strings.TrimSpace(request.Name)
	}
	if name == "" {
		name = pluginID
	}
	version := strings.TrimSpace(descriptor.Metadata.Version)
	if version == "" {
		version = strings.TrimSpace(request.Version)
	}
	hostLabel := strings.TrimSpace(request.HostLabel)
	if len(hostLabel) > maxSessionHostLabel {
		hostLabel = hostLabel[:maxSessionHostLabel]
	}
	concurrency := request.Concurrency
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > 16 {
		concurrency = 16
	}
	spec := buildSpec(pluginID, name, descriptor, request.Keywords, accepted)
	if conflicts := router.CheckCommandConflicts([]domain.PluginSpec{spec}); len(conflicts) > 0 {
		return response, errConflict("command_conflict", strings.Join(conflicts, "；"), false)
	}
	info := SessionInfo{
		PluginID:       pluginID,
		Name:           name,
		Version:        version,
		HostLabel:      hostLabel,
		PID:            request.PID,
		DescriptorJSON: descriptorJSON,
		Descriptor:     descriptor,
		Spec:           spec,
		Capabilities:   capabilitySpecs(accepted),
		StartedAt:      time.Now(),
		LastActivity:   time.Now(),
		RemoteAddr:     remoteAddr,
	}

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return response, errUnavailable("development bridge is shutting down")
	}
	if len(r.sessions) >= r.opts.MaxSessions {
		r.mu.Unlock()
		return response, errConflict("too_many_sessions", "too many development sessions", false)
	}
	existing := r.byPlugin[pluginID]
	var replaced *session
	if existing != nil {
		replaced = r.removeLocked(existing)
	}
	r.mu.Unlock()

	if replaced != nil {
		r.releaseSession(replaced, "replaced", "replaced by a new registration")
	}
	if r.opts.OnReserve != nil {
		if err := r.opts.OnReserve(info); err != nil {
			return response, errConflict("capability_conflict", err.Error(), false)
		}
	}

	sessionID, err := security.RandomToken(16)
	if err != nil {
		if r.opts.OnRelease != nil {
			r.opts.OnRelease(info)
		}
		return response, &BridgeError{Status: http.StatusInternalServerError, Code: "session_id_failed", Message: "could not create a session"}
	}
	info.ID = sessionID
	created := &session{
		info:      info,
		done:      make(chan struct{}),
		pending:   make(map[string]*waiter),
		sem:       make(chan struct{}, concurrency),
		createdAt: time.Now(),
		lastSeen:  time.Now(),
	}
	created.timer = time.AfterFunc(r.opts.PendingTTL, func() { r.expirePending(sessionID) })

	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		if r.opts.OnRelease != nil {
			r.opts.OnRelease(info)
		}
		return response, errUnavailable("development bridge is shutting down")
	}
	r.sessions[sessionID] = created
	r.byPlugin[pluginID] = created
	r.mu.Unlock()

	r.audit("dev.register", pluginID, shortID(sessionID))
	response = protocol.RegisterResponse{
		SessionID:            sessionID,
		PluginID:             pluginID,
		HeartbeatSeconds:     int(r.opts.Heartbeat / time.Second),
		MaxInlineBytes:       r.opts.MaxInlineBytes,
		AcceptedCapabilities: capabilityNames(accepted),
		IgnoredCapabilities:  ignored,
		ServerTime:           time.Now(),
	}
	return response, nil
}

// Stream attaches the single SSE stream of a session.
func (r *Registry) Stream(ctx context.Context, sessionID string, w http.ResponseWriter) *BridgeError {
	r.mu.Lock()
	current := r.sessions[sessionID]
	if current == nil || current.closed {
		r.mu.Unlock()
		return errNotFound("session_not_found", "session is not registered")
	}
	if current.attached {
		r.mu.Unlock()
		return errConflict("already_attached", "session already has an active stream", false)
	}
	prepareSSEHeaders(w)
	writer := newStreamWriter(w)
	current.attached = true
	current.stream = writer
	current.info.AttachedAt = time.Now()
	current.lastSeen = time.Now()
	if current.timer != nil {
		current.timer.Stop()
		current.timer = nil
	}
	done := current.done
	r.mu.Unlock()

	defer r.detach(sessionID, "stream_closed", "")
	if err := writer.send(protocol.Frame{V: protocol.Version, Type: "heartbeat", TS: time.Now()}); err != nil {
		return nil
	}
	r.touch(sessionID)
	ticker := time.NewTicker(r.opts.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-done:
			return nil
		case <-ticker.C:
			if err := writer.send(protocol.Frame{V: protocol.Version, Type: "heartbeat", TS: time.Now()}); err != nil {
				return nil
			}
			r.touch(sessionID)
		}
	}
}

// SubmitResult correlates a development-host result with a pending invoke.
func (r *Registry) SubmitResult(_ context.Context, sessionID string, result protocol.ResultRequest) *BridgeError {
	if result.V != protocol.Version {
		return errBadRequest("unsupported_version", "unsupported result protocol version")
	}
	if strings.TrimSpace(result.RequestID) == "" {
		return errBadRequest("invalid_request_id", "request_id is empty")
	}
	r.mu.Lock()
	current := r.sessions[sessionID]
	if current == nil || current.closed {
		r.mu.Unlock()
		return nil
	}
	entry := current.pending[result.RequestID]
	if entry == nil {
		r.mu.Unlock()
		return nil
	}
	if entry.kind != "" && result.Kind != "" && entry.kind != result.Kind {
		r.mu.Unlock()
		return errConflict("kind_mismatch", "result kind does not match the invoke kind", false)
	}
	delete(current.pending, result.RequestID)
	current.lastSeen = time.Now()
	r.mu.Unlock()

	if !result.OK && result.Error == nil {
		result.Error = protocol.ErrorFromSDK(sdk.NewError(sdk.CategoryInternal, "devbridge.result", "development host returned an empty error"))
	}
	select {
	case entry.ch <- result:
	default:
	}
	return nil
}

// HostInvoke executes one host capability for an attached plugin. The method
// name selects the host operation, so adding a capability does not require a
// new bridge endpoint or a parallel implementation on the development host.
func (r *Registry) HostInvoke(ctx context.Context, sessionID string, request protocol.HostInvokeRequest) (protocol.HostInvokeResponse, *BridgeError) {
	var response protocol.HostInvokeResponse
	if request.V != protocol.Version {
		return response, errBadRequest("unsupported_version", "unsupported host invoke protocol version")
	}
	method := strings.ToLower(strings.TrimSpace(request.Method))
	if method == "" {
		return response, errBadRequest("invalid_method", "method is empty")
	}
	r.mu.Lock()
	current := r.sessions[sessionID]
	if current == nil || current.closed || !current.attached {
		r.mu.Unlock()
		return response, errUnavailable("session is not attached")
	}
	pluginID := current.info.PluginID
	current.lastSeen = time.Now()
	r.mu.Unlock()
	if r.opts.HostCalls == nil {
		return response, errUnavailable("host capabilities are not available")
	}

	switch method {
	case protocol.MethodSendText:
		var params protocol.SendTextParams
		if bridgeErr := decodeHostParams(request.Params, &params); bridgeErr != nil {
			return response, bridgeErr
		}
		if bridgeErr := validateTarget(params.Target); bridgeErr != nil {
			return response, bridgeErr
		}
		if strings.TrimSpace(params.Text) == "" {
			return response, errBadRequest("invalid_text", "text is empty")
		}
		if len(params.Text) > 32<<10 {
			return response, errBadRequest("invalid_text", "text is too large")
		}
		if len(params.Mentions) > 32 {
			return response, errBadRequest("invalid_mentions", "too many mentions")
		}
		result, err := r.opts.HostCalls.SendText(ctx, pluginID, params.Target, params.Text, params.Mentions)
		if err != nil {
			response.Error = protocol.ErrorFromSDK(err)
			return response, nil
		}
		return hostResult(response, protocol.SendResultToDTO(result))
	case protocol.MethodSendMedia:
		var params protocol.SendMediaParams
		if bridgeErr := decodeHostParams(request.Params, &params); bridgeErr != nil {
			return response, bridgeErr
		}
		if bridgeErr := validateTarget(params.Target); bridgeErr != nil {
			return response, bridgeErr
		}
		if message.Type(params.Type) != message.TypeImage {
			return response, errBadRequest("unsupported_media", "only image uploads are supported")
		}
		if len(params.Data) == 0 {
			return response, errBadRequest("invalid_media", "image is empty")
		}
		if len(params.Data) > maxMediaBytes {
			return response, errPayloadTooLarge("image is too large")
		}
		if len(params.Name) > 200 {
			return response, errBadRequest("invalid_media", "name is too long")
		}
		result, err := r.opts.HostCalls.SendMedia(ctx, pluginID, params.Target, params.Data, params.Name)
		if err != nil {
			response.Error = protocol.ErrorFromSDK(err)
			return response, nil
		}
		return hostResult(response, protocol.SendResultToDTO(result))
	case protocol.MethodDownload:
		var params protocol.DownloadParams
		if bridgeErr := decodeHostParams(request.Params, &params); bridgeErr != nil {
			return response, bridgeErr
		}
		if params.Message == nil {
			return response, errBadRequest("invalid_message", "message is required")
		}
		source, err := params.Message.ToSDK()
		if err != nil {
			return response, errBadRequest("invalid_message", err.Error())
		}
		data, contentType, err := r.opts.HostCalls.Download(ctx, pluginID, source)
		if err != nil {
			response.Error = protocol.ErrorFromSDK(err)
			return response, nil
		}
		if len(data) == 0 {
			response.Error = protocol.ErrorFromSDK(sdk.NewError(sdk.CategoryNotFound, "messages.download", "host returned an empty image"))
			return response, nil
		}
		if len(data) > maxMediaBytes {
			return response, errPayloadTooLarge("image is too large")
		}
		return hostResult(response, protocol.DownloadResult{Data: data, ContentType: contentType})
	default:
		return response, errBadRequest("unsupported_host_method", fmt.Sprintf("host method %q is not available", request.Method))
	}
}

func validateTarget(target string) *BridgeError {
	if strings.TrimSpace(target) == "" {
		return errBadRequest("invalid_target", "target is empty")
	}
	if len(target) > 256 {
		return errBadRequest("invalid_target", "target is too long")
	}
	return nil
}

func decodeHostParams(raw json.RawMessage, target any) *BridgeError {
	if len(bytes.TrimSpace(raw)) == 0 {
		return errBadRequest("invalid_params", "params are required")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errBadRequest("invalid_params", err.Error())
	}
	return nil
}

func hostResult(response protocol.HostInvokeResponse, value any) (protocol.HostInvokeResponse, *BridgeError) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return response, &BridgeError{
			Status: http.StatusInternalServerError, Code: "encode_result_failed", Message: "could not encode the host result",
		}
	}
	response.OK = true
	response.Result = encoded
	return response, nil
}

// CloseSession removes a session and releases its capabilities.
func (r *Registry) CloseSession(_ context.Context, sessionID, reason string) {
	r.mu.Lock()
	current := r.sessions[sessionID]
	if current == nil {
		r.mu.Unlock()
		return
	}
	removed := r.removeLocked(current)
	r.mu.Unlock()
	r.releaseSession(removed, reason, "")
}

// InvokeCapability dispatches a capability request to an attached plugin.
func (r *Registry) InvokeCapability(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest, timeout time.Duration) (pluginabi.CapabilityResult, error) {
	sdkRequest := abi.CapabilityRequestToSDK(request)
	result, err := r.invoke(ctx, pluginID, "capability", &sdkRequest, nil, timeout)
	if err != nil {
		return pluginabi.CapabilityResult{}, abi.FromSDKError(err)
	}
	if !result.OK {
		if result.Error != nil {
			return pluginabi.CapabilityResult{}, abi.FromSDKError(result.Error.ToSDK())
		}
		return pluginabi.CapabilityResult{}, abi.FromSDKError(sdk.NewError(sdk.CategoryInternal, "devbridge.invoke", "development host returned an empty error"))
	}
	value, err := result.Result.ToSDK()
	if err != nil {
		return pluginabi.CapabilityResult{}, abi.FromSDKError(sdk.NewError(sdk.CategoryInternal, "devbridge.invoke", err.Error()))
	}
	return abi.CapabilityResultFromSDK(value), nil
}

// InvokeCommand dispatches a routed command to an attached plugin.
func (r *Registry) InvokeCommand(ctx context.Context, pluginID string, invocation pluginabi.Invocation, timeout time.Duration) error {
	sdkInvocation := abi.InvocationToSDK(invocation)
	result, err := r.invoke(ctx, pluginID, "command", nil, &sdkInvocation, timeout)
	if err != nil {
		return abi.FromSDKError(err)
	}
	if !result.OK {
		if result.Error != nil {
			return abi.FromSDKError(result.Error.ToSDK())
		}
		return abi.FromSDKError(sdk.NewError(sdk.CategoryInternal, "devbridge.invoke", "development host returned an empty error"))
	}
	return nil
}

func (r *Registry) invoke(ctx context.Context, pluginID, kind string, capabilityRequest *capability.Request, commandInvocation *command.Invocation, timeout time.Duration) (protocol.ResultRequest, error) {
	return r.invokeSession(ctx, pluginID, "", kind, capabilityRequest, commandInvocation, timeout)
}

func (r *Registry) invokeSession(ctx context.Context, pluginID, sessionID, kind string, capabilityRequest *capability.Request, commandInvocation *command.Invocation, timeout time.Duration) (protocol.ResultRequest, error) {
	var result protocol.ResultRequest
	r.mu.Lock()
	current := r.byPlugin[pluginID]
	if sessionID != "" {
		current = r.sessions[sessionID]
		if current != nil && current.info.PluginID != pluginID {
			current = nil
		}
	}
	if current == nil || current.closed || !current.attached || current.stream == nil {
		r.mu.Unlock()
		return result, sdk.NewError(sdk.CategoryUnavailable, "devbridge.invoke", "dev plugin is not connected")
	}
	sem := current.sem
	writer := current.stream
	done := current.done
	if sessionID == "" {
		sessionID = current.info.ID
	}
	r.mu.Unlock()

	timeout = clampTimeout(timeout)
	deadline := time.Now().Add(timeout)
	queueTimer := time.NewTimer(timeout)
	defer queueTimer.Stop()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return result, sdk.NewError(sdk.CategoryCanceled, "devbridge.invoke", "invoke cancelled")
	case <-queueTimer.C:
		return result, sdk.NewError(sdk.CategoryResourceExhausted, "devbridge.invoke", "development host is busy")
	case <-done:
		return result, sdk.NewError(sdk.CategoryUnavailable, "devbridge.invoke", "dev plugin disconnected")
	}
	remaining := time.Until(deadline)
	if remaining < minInvokeTimeout {
		remaining = minInvokeTimeout
	}

	requestID, err := security.RandomToken(16)
	if err != nil {
		return result, sdk.NewError(sdk.CategoryInternal, "devbridge.invoke", "could not create request id")
	}
	entry := &waiter{kind: kind, ch: make(chan protocol.ResultRequest, 1)}
	r.mu.Lock()
	if current.closed || !current.attached {
		r.mu.Unlock()
		return result, sdk.NewError(sdk.CategoryUnavailable, "devbridge.invoke", "dev plugin is not connected")
	}
	current.pending[requestID] = entry
	current.lastSeen = time.Now()
	r.mu.Unlock()

	frame := protocol.Frame{
		V: protocol.Version, Type: "invoke", RequestID: requestID, Kind: kind,
		TimeoutMS: remaining.Milliseconds(),
	}
	if capabilityRequest != nil {
		frame.Capability = protocol.CapabilityRequestToDTO(*capabilityRequest)
	}
	if commandInvocation != nil {
		frame.Command = protocol.CommandToDTO(*commandInvocation)
	}
	if err := writer.send(frame); err != nil {
		r.removeWaiter(sessionID, requestID, entry)
		r.detach(sessionID, "stream_write_failed", "")
		return result, sdk.NewError(sdk.CategoryUnavailable, "devbridge.invoke", "development host stream is closed")
	}

	timer := time.NewTimer(remaining)
	defer timer.Stop()
	select {
	case value := <-entry.ch:
		return value, nil
	case <-ctx.Done():
		r.removeWaiter(sessionID, requestID, entry)
		return result, sdk.NewError(sdk.CategoryCanceled, "devbridge.invoke", "invoke cancelled")
	case <-timer.C:
		r.removeWaiter(sessionID, requestID, entry)
		return result, sdk.NewError(sdk.CategoryDeadlineExceeded, "devbridge.invoke", "development host did not answer in time")
	case <-done:
		r.removeWaiter(sessionID, requestID, entry)
		return result, sdk.NewError(sdk.CategoryUnavailable, "devbridge.invoke", "dev plugin disconnected")
	}
}

// Attached reports whether a plugin currently has an attached session.
func (r *Registry) Attached(pluginID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.byPlugin[pluginID]
	return current != nil && !current.closed && current.attached
}

// Specs returns the route specifications of all attached sessions.
func (r *Registry) Specs() []domain.PluginSpec {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]domain.PluginSpec, 0, len(r.sessions))
	for _, current := range r.sessions {
		if !current.attached || current.closed {
			continue
		}
		result = append(result, cloneSpec(current.info.Spec))
	}
	return result
}

// Snapshot returns attached sessions for the admin panel.
func (r *Registry) Snapshot() []pluginabi.DevSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]pluginabi.DevSession, 0, len(r.sessions))
	for _, current := range r.sessions {
		if !current.attached || current.closed {
			continue
		}
		info := cloneSessionInfo(current.info)
		view := pluginabi.DevSession{
			ID: info.ID, PluginID: info.PluginID, Name: info.Name, Version: info.Version,
			HostLabel: info.HostLabel, AttachedAt: info.AttachedAt, LastActivity: info.LastActivity,
		}
		for _, specification := range info.Capabilities {
			view.Capabilities = append(view.Capabilities, specification.Name)
		}
		for _, command := range info.Spec.Commands {
			view.Commands = append(view.Commands, "/"+command.Root)
		}
		result = append(result, view)
	}
	return result
}

func capabilitySpecs(values []capability.Spec) []pluginabi.CapabilitySpec {
	result := make([]pluginabi.CapabilitySpec, 0, len(values))
	for _, value := range values {
		result = append(result, abi.CapabilitySpecFromSDK(value))
	}
	return result
}

// Shutdown removes every session and releases capabilities.
func (r *Registry) Shutdown(_ context.Context) {
	r.registerMu.Lock()
	defer r.registerMu.Unlock()
	r.mu.Lock()
	r.closed = true
	all := make([]*session, 0, len(r.sessions))
	for _, current := range r.sessions {
		all = append(all, current)
	}
	r.sessions = make(map[string]*session)
	r.byPlugin = make(map[string]*session)
	for _, current := range all {
		current.closed = true
		if current.timer != nil {
			current.timer.Stop()
			current.timer = nil
		}
		close(current.done)
	}
	r.mu.Unlock()
	for _, current := range all {
		r.releaseSession(current, "server_shutdown", "")
	}
}

func (r *Registry) removeLocked(current *session) *session {
	if current == nil || current.closed {
		return nil
	}
	current.closed = true
	if r.sessions[current.info.ID] == current {
		delete(r.sessions, current.info.ID)
	}
	if r.byPlugin[current.info.PluginID] == current {
		delete(r.byPlugin, current.info.PluginID)
	}
	if current.timer != nil {
		current.timer.Stop()
		current.timer = nil
	}
	close(current.done)
	return current
}

func (r *Registry) releaseSession(current *session, reason, auditDetail string) {
	if current == nil {
		return
	}
	if current.stream != nil {
		_ = current.stream.send(protocol.Frame{V: protocol.Version, Type: "close", Reason: reason})
	}
	r.failPending(current, reason)
	if r.opts.OnRelease != nil {
		r.opts.OnRelease(current.info)
	}
	r.audit("dev.disconnect", current.info.PluginID, shortID(current.info.ID)+" "+reason+" "+auditDetail)
}

func (r *Registry) detach(sessionID, reason, auditDetail string) {
	r.mu.Lock()
	current := r.sessions[sessionID]
	if current == nil {
		r.mu.Unlock()
		return
	}
	removed := r.removeLocked(current)
	r.mu.Unlock()
	r.releaseSession(removed, reason, auditDetail)
}

func (r *Registry) expirePending(sessionID string) {
	r.mu.Lock()
	current := r.sessions[sessionID]
	if current == nil || current.attached || current.closed {
		r.mu.Unlock()
		return
	}
	removed := r.removeLocked(current)
	r.mu.Unlock()
	r.releaseSession(removed, "registration_expired", "dev host did not open the stream")
}

func (r *Registry) failPending(current *session, reason string) {
	if current == nil || len(current.pending) == 0 {
		return
	}
	r.mu.Lock()
	pending := current.pending
	current.pending = make(map[string]*waiter)
	r.mu.Unlock()
	errorDTO := protocol.ErrorFromSDK(sdk.NewError(sdk.CategoryUnavailable, "devbridge.invoke", "development host disconnected: "+reason))
	for requestID, entry := range pending {
		select {
		case entry.ch <- protocol.ResultRequest{
			V: protocol.Version, RequestID: requestID, Kind: entry.kind, OK: false, Error: errorDTO,
		}:
		default:
		}
	}
}

func (r *Registry) removeWaiter(sessionID, requestID string, entry *waiter) {
	r.mu.Lock()
	defer r.mu.Unlock()
	current := r.sessions[sessionID]
	if current == nil {
		return
	}
	if current.pending[requestID] == entry {
		delete(current.pending, requestID)
	}
}

func (r *Registry) touch(sessionID string) {
	r.mu.Lock()
	if current := r.sessions[sessionID]; current != nil {
		current.lastSeen = time.Now()
	}
	r.mu.Unlock()
}

func (r *Registry) audit(action, subject, detail string) {
	if r.opts.Audit != nil {
		r.opts.Audit(action, subject, detail)
	}
}

func allowlisted(values []string, pluginID string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == pluginID {
			return true
		}
	}
	return false
}

func classifyCapabilities(specs []capability.Spec) ([]capability.Spec, []string, *BridgeError) {
	accepted := make([]capability.Spec, 0, len(specs))
	ignored := make([]string, 0)
	for _, spec := range specs {
		name := strings.ToLower(strings.TrimSpace(spec.Name))
		if name == "" {
			continue
		}
		if name == strings.ToLower(domain.CapabilityAI) {
			return nil, nil, errConflict("unsupported_capability", "relaybot.ai.decide.v1 is not supported by the development bridge", false)
		}
		if name == strings.ToLower(domain.CapabilityKeyword) {
			accepted = append(accepted, spec)
			continue
		}
		ignored = append(ignored, spec.Name)
	}
	return accepted, ignored, nil
}

func buildSpec(pluginID, name string, descriptor plugin.Descriptor, keywords []protocol.KeywordDTO, accepted []capability.Spec) domain.PluginSpec {
	capabilities := make(map[string]bool, len(accepted))
	for _, spec := range accepted {
		capabilities[strings.ToLower(strings.TrimSpace(spec.Name))] = true
	}
	keywordSpecs := make([]domain.KeywordSpec, 0, len(keywords))
	for _, keyword := range keywords {
		value := strings.TrimSpace(keyword.Keyword)
		if value == "" {
			continue
		}
		keywordSpecs = append(keywordSpecs, domain.KeywordSpec{
			Keyword: value,
			Alias:   strings.Join(keyword.Aliases, ","),
		})
	}
	return domain.PluginSpec{
		ID:           pluginID,
		Name:         name,
		SortOrder:    1000,
		Keywords:     keywordSpecs,
		Commands:     domain.CommandsFromSchema(abi.SchemaFromSDK(descriptor.Commands)),
		Capabilities: capabilities,
		AIReady:      false,
	}
}

func normalizeDescriptor(descriptor plugin.Descriptor) (string, error) {
	encoded, err := json.Marshal(descriptor)
	if err != nil {
		return "", err
	}
	return store.NormalizeDescriptorJSON(encoded)
}

func capabilityNames(specs []capability.Spec) []string {
	result := make([]string, 0, len(specs))
	for _, spec := range specs {
		result = append(result, spec.Name)
	}
	return result
}

func clampTimeout(value time.Duration) time.Duration {
	if value <= 0 {
		return 15 * time.Second
	}
	if value < minInvokeTimeout {
		return minInvokeTimeout
	}
	if value > maxInvokeTimeout {
		return maxInvokeTimeout
	}
	return value
}

func shortID(value string) string {
	if len(value) <= 8 {
		return value
	}
	return value[:8]
}

func cloneSessionInfo(value SessionInfo) SessionInfo {
	value.Capabilities = append([]pluginabi.CapabilitySpec(nil), value.Capabilities...)
	value.Spec = cloneSpec(value.Spec)
	value.Descriptor.DefaultConfig = append([]byte(nil), value.Descriptor.DefaultConfig...)
	return value
}

func cloneSpec(value domain.PluginSpec) domain.PluginSpec {
	value.Keywords = append([]domain.KeywordSpec(nil), value.Keywords...)
	value.Commands = append([]domain.CommandSpec(nil), value.Commands...)
	if value.Capabilities != nil {
		capabilities := make(map[string]bool, len(value.Capabilities))
		for key, enabled := range value.Capabilities {
			capabilities[key] = enabled
		}
		value.Capabilities = capabilities
	}
	return value
}
