package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/store"
)

// Admin tool invocation limits. The endpoint has its own timeout so a tool can
// never hold an admin session's request for the plugin delivery TTL (2 minutes),
// and its response is bounded so a runaway tool cannot exhaust the panel.
const (
	toolInvokeTimeout         = 30 * time.Second
	toolInvokeMaxRequestBytes = 1 << 20
	toolInvokeMaxResultBytes  = 1 << 20
)

// Admin tool error codes. They are part of docs/plugin-contract.md §11.2 and
// let a caller branch without matching message text.
const (
	toolErrorInvalidRequest = "invalid_request"
	toolErrorPluginNotFound = "plugin_not_found"
	toolErrorPluginOffline  = "plugin_offline"
	toolErrorToolNotFound   = "tool_not_found"
	toolErrorInvalidArgs    = "invalid_args"
	toolErrorTimeout        = "timeout"
	toolErrorPluginError    = "plugin_error"
)

// ToolInvoker is the plugin-runtime surface behind the admin invoke endpoint.
// It is injected by the host so the web package does not depend on the runtime.
type ToolInvoker interface {
	// InvokeTool calls one tool of one plugin. caller is recorded on the audit
	// row; arguments are never recorded.
	InvokeTool(ctx context.Context, caller, pluginID, toolName string, arguments json.RawMessage) (protocol.ToolResult, error)
	// PluginState reports whether the host knows the plugin at all (an
	// installation record or a registration this run), and whether it is
	// online right now. The endpoint uses the pair to tell a typo
	// (plugin_not_found) from a plugin that is simply not running.
	PluginState(pluginID string) (known, online bool)
}

// SetToolInvoker injects the plugin tool surface. It is nil until the runtime
// wires it; the endpoint then answers 503.
func (s *Server) SetToolInvoker(invoker ToolInvoker) {
	if s == nil {
		return
	}
	s.toolInvoker = invoker
}

type toolInvokeRequest struct {
	Arguments json.RawMessage `json:"arguments"`
}

type toolInvokeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type toolInvokeResponse struct {
	OK     bool                 `json:"ok"`
	Result *protocol.ToolResult `json:"result,omitempty"`
	Error  *toolInvokeError     `json:"error,omitempty"`
}

// handlePluginToolInvoke is the administrator JSON entry to a plugin tool:
// POST /api/plugins/{pluginId}/tools/{toolName}/invoke with
// {"arguments": {...}}. It authenticates like every other panel POST (session
// cookie, same-origin, CSRF token accepted as X-CSRF-Token) and reuses
// Runtime.CallToolFor, which validates the arguments against the tool's input
// schema and records the existing tool.call audit row under caller
// "admin:<actor>". Only the schema, never an argument value, reaches the audit
// detail.
func (s *Server) handlePluginToolInvoke(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.PathValue("pluginId"))
	toolName := strings.TrimSpace(r.PathValue("toolName"))
	subject := pluginID + "." + toolName
	caller := "admin:" + session.Actor
	if pluginID == "" || toolName == "" {
		writeToolError(w, http.StatusBadRequest, toolErrorInvalidRequest,
			"plugin id and tool name are required")
		return
	}
	if s.toolInvoker == nil {
		writeToolError(w, http.StatusServiceUnavailable, toolErrorPluginError,
			"tool invocation is not configured on this host")
		return
	}

	arguments, ok := readToolArguments(w, r)
	if !ok {
		_ = s.store.AddAudit(r.Context(), caller, "tool.call", subject,
			"error code="+toolErrorInvalidRequest)
		return
	}

	known, online := s.toolInvoker.PluginState(pluginID)
	if !known {
		_ = s.store.AddAudit(r.Context(), caller, "tool.call", subject,
			"error code="+toolErrorPluginNotFound)
		writeToolError(w, http.StatusNotFound, toolErrorPluginNotFound,
			fmt.Sprintf("plugin %q is not installed or was never registered", pluginID))
		return
	}
	if !online {
		_ = s.store.AddAudit(r.Context(), caller, "tool.call", subject,
			"error code="+toolErrorPluginOffline)
		writeToolError(w, http.StatusServiceUnavailable, toolErrorPluginOffline,
			fmt.Sprintf("plugin %q is not online", pluginID))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), toolInvokeTimeout)
	defer cancel()
	result, err := s.toolInvoker.InvokeTool(ctx, caller, pluginID, toolName, arguments)
	if err != nil {
		code, status := classifyToolError(err, s.toolInvoker, pluginID)
		writeToolError(w, status, code, err.Error())
		return
	}

	payload := toolInvokeResponse{OK: true, Result: &result}
	encoded, err := json.Marshal(payload)
	if err != nil {
		writeToolError(w, http.StatusBadGateway, toolErrorPluginError,
			"tool result cannot be encoded: "+err.Error())
		return
	}
	if len(encoded) > toolInvokeMaxResultBytes {
		writeToolError(w, http.StatusBadGateway, toolErrorPluginError,
			fmt.Sprintf("tool result exceeds %d bytes", toolInvokeMaxResultBytes))
		return
	}
	writeJSONStatus(w, http.StatusOK, payload)
}

// readToolArguments reads and validates the JSON request body. An empty body
// means "no arguments" (the schema decides whether that is acceptable). On a
// malformed body it writes the error response and returns ok=false.
func readToolArguments(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	if contentType := strings.TrimSpace(r.Header.Get("Content-Type")); contentType != "" &&
		!strings.HasPrefix(strings.ToLower(contentType), "application/json") {
		writeToolError(w, http.StatusBadRequest, toolErrorInvalidRequest,
			"request body must be application/json")
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, toolInvokeMaxRequestBytes+1))
	if err != nil {
		writeToolError(w, http.StatusBadRequest, toolErrorInvalidRequest,
			"cannot read request body: "+err.Error())
		return nil, false
	}
	if len(body) > toolInvokeMaxRequestBytes {
		writeToolError(w, http.StatusBadRequest, toolErrorInvalidRequest,
			fmt.Sprintf("request body exceeds %d bytes", toolInvokeMaxRequestBytes))
		return nil, false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return nil, true
	}
	var request toolInvokeRequest
	if err := json.Unmarshal(body, &request); err != nil {
		writeToolError(w, http.StatusBadRequest, toolErrorInvalidRequest,
			"request body must be a JSON object with an arguments field: "+err.Error())
		return nil, false
	}
	return request.Arguments, true
}

// classifyToolError maps a runtime error onto the endpoint's stable codes. A
// tool's own failure is plugin_error; only sentinels the runtime raises before
// invoking the tool (missing tool, schema rejection, plugin gone) keep their
// own codes.
func classifyToolError(err error, invoker ToolInvoker, pluginID string) (string, int) {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return toolErrorTimeout, http.StatusGatewayTimeout
	case errors.Is(err, channel.ErrNotFound):
		return toolErrorToolNotFound, http.StatusNotFound
	case errors.Is(err, channel.ErrInvalid):
		return toolErrorInvalidArgs, http.StatusBadRequest
	case errors.Is(err, channel.ErrUnsupported):
		return toolErrorInvalidRequest, http.StatusBadRequest
	case errors.Is(err, channel.ErrUnavailable):
		// The runtime reports a dead session as unavailable. Re-check now: a
		// plugin that disappeared during the call is offline, not broken.
		if _, online := invoker.PluginState(pluginID); !online {
			return toolErrorPluginOffline, http.StatusServiceUnavailable
		}
		return toolErrorPluginError, http.StatusBadGateway
	default:
		return toolErrorPluginError, http.StatusBadGateway
	}
}

func writeToolError(w http.ResponseWriter, status int, code, message string) {
	writeJSONStatus(w, status, toolInvokeResponse{
		Error: &toolInvokeError{Code: code, Message: message},
	})
}
