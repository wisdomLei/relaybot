// Package mcptest provides a tiny in-process MCP server used by tests. It is a
// normal package because two test packages launch it as a child process; it is
// only imported from _test.go files, so it never ships in a binary.
package mcptest

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"testing"
	"time"
)

const (
	// EnvHelper marks a child that should speak MCP instead of running tests.
	EnvHelper = "RELAYBOT_MCP_TEST_HELPER"
	// EnvProtocol overrides the protocol version the helper reports.
	EnvProtocol = "RELAYBOT_MCP_TEST_PROTOCOL"
	// EnvPages makes tools/list paginate across two pages.
	EnvPages = "RELAYBOT_MCP_TEST_PAGES"
	// EnvQuitTool adds a "quit" tool that exits the server shortly after its
	// reply, so tests can observe a server disappearing.
	EnvQuitTool = "RELAYBOT_MCP_TEST_QUIT_TOOL"
)

// Command launches the helper as a subprocess of the current test binary.
// The caller must define TestMCPHelperProcess in its own package.
func Command() []string {
	return []string{os.Args[0], "-test.run=^TestMCPHelperProcess$"}
}

// ServeIfHelper blocks serving MCP when the process was started as a helper.
// It exits the process directly so the testing framework never writes its
// PASS line into the protocol stream.
func ServeIfHelper(t *testing.T) {
	_ = t
	if os.Getenv(EnvHelper) != "1" {
		return
	}
	Serve(os.Stdin, os.Stdout)
	os.Exit(0)
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve runs the helper protocol until the input stream closes.
func Serve(input io.Reader, output io.Writer) {
	decoder := json.NewDecoder(input)
	encoder := json.NewEncoder(output)
	for {
		var req request
		if err := decoder.Decode(&req); err != nil {
			return
		}
		if req.Method == "" || len(req.ID) == 0 {
			// Notifications (initialized, cancelled) need no reply.
			continue
		}
		reply := handle(req)
		if err := encoder.Encode(reply); err != nil {
			return
		}
	}
}

func handle(req request) response {
	reply := response{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		version := os.Getenv(EnvProtocol)
		if version == "" {
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &params)
			version = params.ProtocolVersion
		}
		reply.Result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "relaybot-test-server", "version": "1.0.0"},
		}
	case "ping":
		reply.Result = map[string]any{}
	case "tools/list":
		var params struct {
			Cursor string `json:"cursor"`
		}
		_ = json.Unmarshal(req.Params, &params)
		tools := allTools()
		if os.Getenv(EnvPages) == "2" {
			if params.Cursor == "" {
				tools = tools[:2]
				reply.Result = map[string]any{"tools": tools, "nextCursor": "page2"}
				return reply
			}
			tools = tools[2:]
		}
		reply.Result = map[string]any{"tools": tools}
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(req.Params, &params)
		result, err := call(params.Name, params.Arguments)
		if err != nil {
			reply.Error = &rpcError{Code: -32602, Message: err.Error()}
			return reply
		}
		reply.Result = result
	default:
		reply.Error = &rpcError{Code: -32601, Message: "method not found"}
	}
	return reply
}

func allTools() []map[string]any {
	textSchema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"text": map[string]any{"type": "string"}},
		"required":   []string{"text"},
	}
	tools := []map[string]any{
		{"name": "echo", "description": "echo text", "inputSchema": textSchema},
		{"name": "slow", "description": "sleep", "inputSchema": map[string]any{"type": "object"}},
		{"name": "big", "description": "large text", "inputSchema": map[string]any{"type": "object"}},
		{"name": "fail", "description": "tool error", "inputSchema": map[string]any{"type": "object"}},
		{"name": "structured", "description": "structured result", "inputSchema": map[string]any{"type": "object"}},
	}
	if os.Getenv(EnvQuitTool) == "1" {
		tools = append(tools, map[string]any{
			"name":        "quit",
			"description": "exit after replying",
			"inputSchema": map[string]any{"type": "object"},
		})
	}
	return tools
}

func call(name string, arguments json.RawMessage) (map[string]any, error) {
	var args map[string]any
	if len(arguments) > 0 {
		if err := json.Unmarshal(arguments, &args); err != nil {
			return nil, fmt.Errorf("arguments: %w", err)
		}
	}
	switch name {
	case "echo":
		text, _ := args["text"].(string)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
		}, nil
	case "slow":
		milliseconds := 2000
		if value, ok := args["ms"].(float64); ok && value > 0 {
			milliseconds = int(value)
		}
		time.Sleep(time.Duration(milliseconds) * time.Millisecond)
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "late"}},
		}, nil
	case "big":
		size := 4096
		if value, ok := args["size"].(float64); ok && value > 0 {
			size = int(value)
		}
		text := make([]byte, size)
		for index := range text {
			text[index] = 'x'
		}
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(text)}},
		}, nil
	case "fail":
		return map[string]any{
			"isError": true,
			"content": []map[string]any{{"type": "text", "text": "boom"}},
		}, nil
	case "structured":
		return map[string]any{
			"content":           []map[string]any{{"type": "text", "text": "ok"}},
			"structuredContent": map[string]any{"answer": 42},
		}, nil
	case "quit":
		go func() {
			time.Sleep(100 * time.Millisecond)
			os.Exit(0)
		}()
		return map[string]any{
			"content": []map[string]any{{"type": "text", "text": "bye"}},
		}, nil
	default:
		return nil, fmt.Errorf("unknown tool %q", name)
	}
}
