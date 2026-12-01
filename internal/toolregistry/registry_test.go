package toolregistry

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relaybot/internal/mcpclient"
	"relaybot/internal/mcptest"
)

// TestMCPHelperProcess is the entry point used by mcptest.Command.
func TestMCPHelperProcess(t *testing.T) {
	mcptest.ServeIfHelper(t)
}

type auditRecord struct {
	actor, action, subject, detail string
}

func openRegistry(t *testing.T, plugin PluginConfig, opts Options) (*Registry, *[]auditRecord) {
	t.Helper()
	if plugin.Command == nil {
		plugin.Command = mcptest.Command()
	}
	if plugin.Env == nil {
		plugin.Env = map[string]string{mcptest.EnvHelper: "1"}
	}
	cfg := FileConfig{Plugins: []PluginConfig{plugin}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "tool-plugins.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	records := &[]auditRecord{}
	opts.Audit = func(_ context.Context, actor, action, subject, detail string) {
		*records = append(*records, auditRecord{actor, action, subject, detail})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	registry, err := Open(ctx, path, opts)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		registry.Shutdown(shutdown)
	})
	return registry, records
}

func TestOpenListsAndCallsAllowedTools(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo", "structured"}},
	}, Options{})
	tools := registry.Tools("")
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.QualifiedName)
	}
	if strings.Join(names, ",") != "test.echo,test.structured" {
		t.Fatalf("tools = %v", names)
	}
	result, err := registry.Call(context.Background(), "test.echo", json.RawMessage(`{"text":"hi"}`), CallOptions{})
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "hi" {
		t.Fatalf("result = %+v", result)
	}
	if _, err := registry.Call(context.Background(), "test.slow", nil, CallOptions{}); !errors.Is(err, ErrToolUnavailable) {
		t.Fatalf("slow err = %v", err)
	}
	if _, err := registry.Call(context.Background(), "test.missing", nil, CallOptions{}); !errors.Is(err, ErrUnknownTool) {
		t.Fatalf("missing err = %v", err)
	}
	snapshot := registry.Snapshot()
	if len(snapshot) != 1 || snapshot[0].State != StateReady {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	enabled := map[string]bool{}
	for _, tool := range snapshot[0].Tools {
		enabled[tool.Name] = tool.Enabled
		if tool.Name == "slow" && tool.Reason != "not in allowlist" {
			t.Fatalf("slow reason = %q", tool.Reason)
		}
	}
	if !enabled["echo"] || !enabled["structured"] || enabled["slow"] {
		t.Fatalf("enabled = %v", enabled)
	}
}

func TestSchemaValidation(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo"}},
	}, Options{})
	if _, err := registry.Call(context.Background(), "test.echo", nil, CallOptions{}); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("empty args err = %v", err)
	}
	if _, err := registry.Call(context.Background(), "test.echo", json.RawMessage(`{"text":1}`), CallOptions{}); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("wrong type err = %v", err)
	}
	if _, err := registry.Call(context.Background(), "test.echo", json.RawMessage(`[]`), CallOptions{}); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("array args err = %v", err)
	}
}

func TestSchemaDrift(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:           "test",
		Tools:        ToolsPolicy{Allow: []string{"echo"}},
		SchemaHashes: map[string]string{"echo": "sha256:deadbeef"},
	}, Options{})
	snapshot := registry.Snapshot()
	if len(snapshot[0].Tools) != 5 {
		t.Fatalf("snapshot tools = %+v", snapshot[0].Tools)
	}
	if _, err := registry.Call(context.Background(), "test.echo", json.RawMessage(`{"text":"x"}`), CallOptions{}); !errors.Is(err, ErrToolUnavailable) {
		t.Fatalf("drift err = %v", err)
	}
	for _, tool := range snapshot[0].Tools {
		if tool.Name == "echo" && !strings.Contains(tool.Reason, "schema drift") {
			t.Fatalf("reason = %q", tool.Reason)
		}
	}
}

func TestPinnedSchemaHashEnablesTool(t *testing.T) {
	first, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo"}},
	}, Options{})
	var hash string
	for _, tool := range first.Snapshot()[0].Tools {
		if tool.Name == "echo" {
			hash = tool.SchemaHash
		}
	}
	if hash == "" {
		t.Fatal("no schema hash reported")
	}
	first.Shutdown(context.Background())

	second, _ := openRegistry(t, PluginConfig{
		ID:           "test",
		Tools:        ToolsPolicy{Allow: []string{"echo"}},
		SchemaHashes: map[string]string{"echo": hash},
	}, Options{})
	if _, err := second.Call(context.Background(), "test.echo", json.RawMessage(`{"text":"x"}`), CallOptions{}); err != nil {
		t.Fatalf("Call with pinned hash: %v", err)
	}
}

func TestChannelPolicy(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:       "test",
		Tools:    ToolsPolicy{Allow: []string{"echo"}},
		Channels: []string{"wechat:default"},
	}, Options{})
	args := json.RawMessage(`{"text":"x"}`)
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{ChannelID: "qq:bot"}); !errors.Is(err, ErrChannelDenied) {
		t.Fatalf("qq err = %v", err)
	}
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{ChannelID: "wechat:default"}); err != nil {
		t.Fatalf("wechat err = %v", err)
	}
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{}); err != nil {
		t.Fatalf("console err = %v", err)
	}
	if len(registry.Tools("qq:bot")) != 0 {
		t.Fatal("qq sees the tool")
	}
	if len(registry.Tools("wechat:default")) != 1 {
		t.Fatal("wechat does not see the tool")
	}
}

func TestInternalOnlyChannelPolicy(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo"}},
	}, Options{})
	if len(registry.Tools("wechat:default")) != 0 {
		t.Fatal("channel sees an internal-only tool")
	}
	if len(registry.Tools("")) != 1 {
		t.Fatal("console lost the tool")
	}
	args := json.RawMessage(`{"text":"x"}`)
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{ChannelID: "wechat:default"}); !errors.Is(err, ErrChannelDenied) {
		t.Fatalf("channel call err = %v", err)
	}
}

func TestDestructiveRequiresApproval(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo"}},
		Risk:  RiskDestructive,
	}, Options{})
	args := json.RawMessage(`{"text":"x"}`)
	if len(registry.Tools("")) != 0 {
		t.Fatal("destructive tool entered the trigger table")
	}
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{}); !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("unapproved err = %v", err)
	}
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{Approved: true}); err != nil {
		t.Fatalf("approved err = %v", err)
	}
}

func TestRateLimit(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:     "test",
		Tools:  ToolsPolicy{Allow: []string{"echo"}},
		Limits: Limits{RatePerMinute: 1},
	}, Options{})
	args := json.RawMessage(`{"text":"x"}`)
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Call(context.Background(), "test.echo", args, CallOptions{}); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("second call err = %v", err)
	}
}

func TestResultTruncation(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:     "test",
		Tools:  ToolsPolicy{Allow: []string{"big"}},
		Limits: Limits{MaxResultBytes: 100},
	}, Options{})
	result, err := registry.Call(context.Background(), "test.big", json.RawMessage(`{"size":4096}`), CallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Truncated {
		t.Fatal("result was not truncated")
	}
	if len(result.Content) != 1 || len(result.Content[0].Text) != 100 {
		t.Fatalf("content = %d bytes", len(result.Content[0].Text))
	}
}

func TestToolTimeout(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:     "test",
		Tools:  ToolsPolicy{Allow: []string{"slow"}},
		Limits: Limits{TimeoutSeconds: 1},
	}, Options{})
	started := time.Now()
	_, err := registry.Call(context.Background(), "test.slow", json.RawMessage(`{"ms":5000}`), CallOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
}

func TestInvalidPluginRecord(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:        "Bad ID",
		Tools:     ToolsPolicy{Allow: []string{"echo"}},
		Command:   []string{"ignored"},
		Transport: "streamable-http",
	}, Options{})
	snapshot := registry.Snapshot()
	if len(snapshot) != 1 || snapshot[0].State != StateError {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if !strings.Contains(snapshot[0].Error, "must match") {
		t.Fatalf("error = %q", snapshot[0].Error)
	}
}

func TestAuditDoesNotLeakArguments(t *testing.T) {
	registry, records := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo"}},
	}, Options{})
	if _, err := registry.Call(context.Background(), "test.echo", json.RawMessage(`{"text":"secret-value"}`), CallOptions{Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
	list := *records
	if len(list) != 1 {
		t.Fatalf("audit records = %d", len(list))
	}
	record := list[0]
	if record.actor != "alice" || record.action != "tool.call" || record.subject != "test.echo" {
		t.Fatalf("record = %+v", record)
	}
	if strings.Contains(record.detail, "secret-value") {
		t.Fatalf("detail leaked arguments: %s", record.detail)
	}
	if !strings.Contains(record.detail, "outcome=ok") || !strings.Contains(record.detail, "args=") {
		t.Fatalf("detail = %q", record.detail)
	}
}

func TestServerExitMarksServerUnhealthy(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Env:   map[string]string{mcptest.EnvHelper: "1", mcptest.EnvQuitTool: "1"},
		Tools: ToolsPolicy{Allow: []string{"quit"}},
	}, Options{})
	if _, err := registry.Call(context.Background(), "test.quit", nil, CallOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		snapshot := registry.Snapshot()
		if len(snapshot) == 1 && snapshot[0].State == StateError {
			if snapshot[0].Error != "MCP server disconnected" {
				t.Fatalf("error = %q", snapshot[0].Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("snapshot = %+v", snapshot)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(registry.Tools("")) != 0 {
		t.Fatal("disconnected server still exposes tools")
	}
	if _, err := registry.Call(context.Background(), "test.quit", nil, CallOptions{}); !errors.Is(err, ErrToolUnavailable) {
		t.Fatalf("call after exit = %v", err)
	}
}

func TestSchemaHashMatchesClient(t *testing.T) {
	registry, _ := openRegistry(t, PluginConfig{
		ID:    "test",
		Tools: ToolsPolicy{Allow: []string{"echo"}},
	}, Options{})
	var reported string
	for _, tool := range registry.Snapshot()[0].Tools {
		if tool.Name == "echo" {
			reported = tool.SchemaHash
		}
	}
	expected, err := mcpclient.SchemaHash(json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if reported != expected {
		t.Fatalf("reported %s, direct %s", reported, expected)
	}
}
