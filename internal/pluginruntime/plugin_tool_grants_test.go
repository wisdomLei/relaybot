package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func toolPlugin(id, tool string) *fakePlugin {
	return &fakePlugin{id: id, manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: id, Version: "1.0.0",
		Tools: []protocol.ToolDescriptor{{Name: tool, InputSchema: json.RawMessage(`{"type":"object"}`)}},
	}}
}

func toolsCallPayload(t *testing.T, name, via string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"name": name, "arguments": map[string]any{}, "via": via,
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCrossPluginToolCallRequiresGrant(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	caller := toolPlugin("caller", "own")
	callee := toolPlugin("callee", "lookup")
	callee.toolResult = protocol.ToolResult{Content: []protocol.Segment{{Type: "text", Text: "ok"}}}
	runtime.PluginRegistered(caller)
	runtime.PluginRegistered(callee)
	ctx := context.Background()

	_, err := runtime.toolsCall(ctx, "caller", toolsCallPayload(t, "callee.lookup", "page:board"))
	if !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("ungranted error = %v", err)
	}
	if len(callee.toolCalls) != 0 {
		t.Fatal("an ungranted call reached the callee")
	}
	audit, _ := runtime.store.ListAudit(ctx, 20)
	if !auditContains(audit, "tool.call", "status=denied reason=no-grant") {
		t.Fatalf("denied audit missing: %+v", audit)
	}

	if err := runtime.store.GrantPluginTool(ctx, "caller", "callee", "lookup", "admin"); err != nil {
		t.Fatal(err)
	}
	result, err := runtime.toolsCall(ctx, "caller", toolsCallPayload(t, "callee.lookup", "page:board"))
	if err != nil {
		t.Fatalf("granted call: %v", err)
	}
	if len(callee.toolCalls) != 1 {
		t.Fatalf("callee calls = %d", len(callee.toolCalls))
	}
	var response toolCallResponse
	if err := json.Unmarshal(result, &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Content) != 1 || response.Content[0].Text != "ok" {
		t.Fatalf("response = %+v", response)
	}
	audit, _ = runtime.store.ListAudit(ctx, 20)
	if !auditContains(audit, "tool.call", "status=granted") {
		t.Fatalf("granted audit missing: %+v", audit)
	}
	if !auditContains(audit, "tool.call", "via=page:board") {
		t.Fatalf("via missing from audit: %+v", audit)
	}

	if err := runtime.store.RevokePluginTool(ctx, "caller", "callee", "lookup"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.toolsCall(ctx, "caller", toolsCallPayload(t, "callee.lookup", "")); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("revoked call error = %v", err)
	}
}

func TestCrossPluginDenyCanBeDisabled(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	caller := toolPlugin("caller", "own")
	callee := toolPlugin("callee", "lookup")
	runtime.PluginRegistered(caller)
	runtime.PluginRegistered(callee)
	runtime.SetCrossPluginDeny(false)

	if _, err := runtime.toolsCall(context.Background(), "caller", toolsCallPayload(t, "callee.lookup", "")); err != nil {
		t.Fatalf("rollback switch still denied: %v", err)
	}
}

func TestCrossPluginCallLimit(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	caller := toolPlugin("caller", "own")
	callee := toolPlugin("callee", "lookup")
	runtime.PluginRegistered(caller)
	runtime.PluginRegistered(callee)
	ctx := context.Background()
	if err := runtime.store.GrantPluginTool(ctx, "caller", "callee", "lookup", "admin"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	runtime.now = func() time.Time { return now }
	payload := toolsCallPayload(t, "callee.lookup", "")
	for index := 0; index < crossCallsPerMinute; index++ {
		if _, err := runtime.toolsCall(ctx, "caller", payload); err != nil {
			t.Fatalf("call %d: %v", index, err)
		}
	}
	if _, err := runtime.toolsCall(ctx, "caller", payload); !errors.Is(err, channel.ErrRateLimited) {
		t.Fatalf("call over limit error = %v", err)
	}
	now = now.Add(crossCallWindow + time.Second)
	if _, err := runtime.toolsCall(ctx, "caller", payload); err != nil {
		t.Fatalf("call after the window: %v", err)
	}
}

func TestCrossPluginResultIsTruncatedAtOneMiB(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	caller := toolPlugin("caller", "own")
	callee := toolPlugin("callee", "lookup")
	callee.toolResult = protocol.ToolResult{
		Content: []protocol.Segment{{Type: "text", Text: strings.Repeat("a", 2<<20)}},
	}
	runtime.PluginRegistered(caller)
	runtime.PluginRegistered(callee)
	ctx := context.Background()
	if err := runtime.store.GrantPluginTool(ctx, "caller", "callee", "lookup", "admin"); err != nil {
		t.Fatal(err)
	}
	result, err := runtime.toolsCall(ctx, "caller", toolsCallPayload(t, "callee.lookup", ""))
	if err != nil {
		t.Fatalf("truncated call: %v", err)
	}
	if len(result) > maxToolResultBytes {
		t.Fatalf("result size = %d", len(result))
	}
	var response toolCallResponse
	if err := json.Unmarshal(result, &response); err != nil {
		t.Fatal(err)
	}
	if !response.Truncated {
		t.Fatalf("response was not marked truncated: %+v", response)
	}
	audit, _ := runtime.store.ListAudit(ctx, 20)
	if !auditContains(audit, "tool.result.truncated", "status=granted") {
		t.Fatalf("truncation audit missing: %+v", audit)
	}
}

func TestCrossPluginCallToOwnToolStillRejected(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	caller := toolPlugin("caller", "own")
	runtime.PluginRegistered(caller)
	if _, err := runtime.toolsCall(context.Background(), "caller", toolsCallPayload(t, "caller.own", "")); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("own tool error = %v", err)
	}
}

func auditContains(events []domain.AuditEvent, action, detail string) bool {
	for _, event := range events {
		if event.Action == action && strings.Contains(event.Detail, detail) {
			return true
		}
	}
	return false
}
