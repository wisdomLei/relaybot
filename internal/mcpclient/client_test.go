package mcpclient

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"relaybot/internal/mcptest"
)

// TestMCPHelperProcess is the entry point used by mcptest.Command.
func TestMCPHelperProcess(t *testing.T) {
	mcptest.ServeIfHelper(t)
}

func launch(t *testing.T, extraEnv ...string) *Client {
	t.Helper()
	env := append([]string{mcptest.EnvHelper + "=1"}, extraEnv...)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := Launch(ctx, Process{
		Command: mcptest.Command(),
		Env:     env,
	}, Options{Name: "relaybot-test", Version: "test", Timeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestLaunchInitializeListAndCall(t *testing.T) {
	client := launch(t)
	if client.ServerInfo().Name != "relaybot-test-server" {
		t.Fatalf("server info = %+v", client.ServerInfo())
	}
	if client.ProtocolVersion() != ProtocolVersion {
		t.Fatalf("protocol = %q", client.ProtocolVersion())
	}
	tools, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	if strings.Join(names, ",") != "echo,slow,big,fail,structured" {
		t.Fatalf("tools = %v", names)
	}
	result, err := client.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"hello"}`))
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "hello" {
		t.Fatalf("result = %+v", result)
	}
	structured, err := client.CallTool(context.Background(), "structured", nil)
	if err != nil {
		t.Fatalf("CallTool structured: %v", err)
	}
	if string(structured.StructuredContent) != `{"answer":42}` {
		t.Fatalf("structured = %s", structured.StructuredContent)
	}
	if err := client.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	missing, err := client.CallTool(context.Background(), "missing", nil)
	if err == nil {
		t.Fatalf("missing tool returned %+v", missing)
	}
	var rpc *RPCError
	if !errors.As(err, &rpc) || rpc.Code != -32602 {
		t.Fatalf("missing tool error = %v", err)
	}
}

func TestProtocolVersionMismatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := Launch(ctx, Process{
		Command: mcptest.Command(),
		Env:     []string{mcptest.EnvHelper + "=1", mcptest.EnvProtocol + "=1900-01-01"},
	}, Options{Timeout: 5 * time.Second})
	if client != nil {
		_ = client.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported protocol version") {
		t.Fatalf("err = %v", err)
	}
}

func TestToolsListPagination(t *testing.T) {
	client := launch(t, mcptest.EnvPages+"=2")
	tools, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools) != 5 {
		t.Fatalf("tools = %d", len(tools))
	}
}

func TestCancellationKeepsConnectionUsable(t *testing.T) {
	client := launch(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := client.CallTool(ctx, "slow", json.RawMessage(`{"ms":400}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	result, err := client.CallTool(context.Background(), "echo", json.RawMessage(`{"text":"after"}`))
	if err != nil {
		t.Fatalf("call after cancel: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "after" {
		t.Fatalf("result = %+v", result)
	}
}

func TestSchemaHashIgnoresKeyOrder(t *testing.T) {
	left, err := SchemaHash(json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"number"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	right, err := SchemaHash(json.RawMessage(`{"properties":{"b":{"type":"number"},"a":{"type":"string"}},"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	if left != right {
		t.Fatalf("hashes differ: %s vs %s", left, right)
	}
	other, err := SchemaHash(json.RawMessage(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	if other == left {
		t.Fatal("different schemas hashed the same")
	}
	if !strings.HasPrefix(left, "sha256:") {
		t.Fatalf("hash = %s", left)
	}
}
