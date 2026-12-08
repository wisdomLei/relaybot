package scriptplugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

type hostCall struct {
	capability string
	payload    json.RawMessage
}

type fakeHost struct {
	mu        sync.Mutex
	calls     []hostCall
	blobs     map[string][]byte
	responses map[string]json.RawMessage
	errs      map[string]error
	logs      []string
}

func (h *fakeHost) CallHost(_ context.Context, capability string, payload any) (json.RawMessage, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	h.calls = append(h.calls, hostCall{capability: capability, payload: encoded})
	response, ok := h.responses[capability]
	failure := h.errs[capability]
	h.mu.Unlock()
	if failure != nil {
		return nil, failure
	}
	if !ok {
		response = json.RawMessage(`{}`)
	}
	return response, nil
}

func (h *fakeHost) DownloadBlob(_ context.Context, blobID string) ([]byte, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	data, ok := h.blobs[blobID]
	if !ok {
		return nil, "", errors.New("missing blob")
	}
	return data, "text/plain", nil
}

func (h *fakeHost) UploadBlob(_ context.Context, _ string, data []byte) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	id := "blob_uploaded"
	if h.blobs == nil {
		h.blobs = make(map[string][]byte)
	}
	h.blobs[id] = append([]byte(nil), data...)
	return id, nil
}

func (h *fakeHost) Log(level, message string) {
	h.mu.Lock()
	h.logs = append(h.logs, level+":"+message)
	h.mu.Unlock()
}

func (h *fakeHost) callsFor(capability string) []hostCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	var result []hostCall
	for _, call := range h.calls {
		if call.capability == capability {
			result = append(result, call)
		}
	}
	return result
}

func loadTestProgram(t *testing.T, source string, options ProgramOptions) Program {
	t.Helper()
	options.Logger = slog.Default()
	program, err := DefaultEngine().Load([]byte(source), options)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	t.Cleanup(func() { _ = program.Close(context.Background()) })
	return program
}

func testInvocation() protocol.Invocation {
	return protocol.Invocation{
		Kind:      protocol.InvokeTrigger,
		ChannelID: "test",
		Conversation: protocol.Conversation{
			ChannelID: "test", ID: "room-1", ChatType: "group",
		},
		Message:  protocol.MessageRef{ChannelID: "test", ID: "m-1"},
		Body:     "hello",
		Segments: []protocol.Segment{{Type: "text", Text: "hello"}},
	}
}

func TestOnMessageReplyUsesHostService(t *testing.T) {
	host := &fakeHost{}
	program := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			ctx.reply("pong");
		};
	`, ProgramOptions{Host: host})
	if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	calls := host.callsFor("message.send")
	if len(calls) != 1 {
		t.Fatalf("message.send calls = %d", len(calls))
	}
	var outbound protocol.Outbound
	if err := json.Unmarshal(calls[0].payload, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Target.ID != "room-1" || outbound.Target.ChannelID != "test" {
		t.Fatalf("target = %+v", outbound.Target)
	}
	if len(outbound.Segments) != 1 || outbound.Segments[0].Text != "pong" {
		t.Fatalf("segments = %+v", outbound.Segments)
	}
}

func TestOnToolReturnsContentAndStructured(t *testing.T) {
	program := loadTestProgram(t, `
		relaybot.onTool = function (name, args) {
			return {
				content: [{type: "text", text: name + ":" + args.x}],
				structured: {ok: true}
			};
		};
	`, ProgramOptions{Host: &fakeHost{}})
	result, err := program.CallTool(context.Background(), "echo", json.RawMessage(`{"x":7}`))
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "echo:7" {
		t.Fatalf("content = %+v", result.Content)
	}
	if string(result.Structured) != `{"ok":true}` {
		t.Fatalf("structured = %s", result.Structured)
	}
}

func TestConfigIsAvailableToInvocations(t *testing.T) {
	host := &fakeHost{}
	program := loadTestProgram(t, `
		var saved = "";
		relaybot.onConfig = function (config) { saved = config.token; };
		relaybot.onMessage = function (ctx) {
			ctx.reply(saved + ":" + ctx.config.token);
		};
	`, ProgramOptions{Host: host})
	if err := program.Configure(context.Background(), json.RawMessage(`{"token":"abc"}`)); err != nil {
		t.Fatalf("configure: %v", err)
	}
	if string(program.Config()) != `{"token":"abc"}` {
		t.Fatalf("config = %s", program.Config())
	}
	if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	calls := host.callsFor("message.send")
	if len(calls) != 1 {
		t.Fatalf("message.send calls = %d", len(calls))
	}
	var outbound protocol.Outbound
	if err := json.Unmarshal(calls[0].payload, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Segments[0].Text != "abc:abc" {
		t.Fatalf("reply text = %q", outbound.Segments[0].Text)
	}
}

func TestStoragePersistsAndEnforcesQuota(t *testing.T) {
	dataDir := t.TempDir()
	source := `
		relaybot.onMessage = function (ctx) {
			ctx.storage.set("count", {value: 2});
			ctx.reply(ctx.storage.get("count").value + ":" + ctx.storage.list().join(","));
		};
	`
	firstHost := &fakeHost{}
	first := loadTestProgram(t, source, ProgramOptions{
		Host:              firstHost,
		Permissions:       pluginpkg.Permissions{Storage: true},
		DataDir:           dataDir,
		StorageQuotaBytes: 1024,
	})
	if _, err := first.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("first invoke: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(dataDir, "storage.json")); err != nil || len(data) == 0 {
		t.Fatalf("storage file = %q, err %v", data, err)
	}
	_ = first.Close(context.Background())

	secondHost := &fakeHost{}
	second := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			ctx.reply(String(ctx.storage.get("count").value));
		};
	`, ProgramOptions{
		Host:              secondHost,
		Permissions:       pluginpkg.Permissions{Storage: true},
		DataDir:           dataDir,
		StorageQuotaBytes: 1024,
	})
	if _, err := second.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("second invoke: %v", err)
	}
	var outbound protocol.Outbound
	if err := json.Unmarshal(secondHost.callsFor("message.send")[0].payload, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Segments[0].Text != "2" {
		t.Fatalf("persisted value = %q", outbound.Segments[0].Text)
	}

	quotaSource := `
		relaybot.onMessage = function (ctx) {
			ctx.storage.set("big", "x".repeat(4096));
		};
	`
	quotaProgram := loadTestProgram(t, quotaSource, ProgramOptions{
		Host:              &fakeHost{},
		Permissions:       pluginpkg.Permissions{Storage: true},
		DataDir:           t.TempDir(),
		StorageQuotaBytes: 256,
	})
	if _, err := quotaProgram.Invoke(context.Background(), testInvocation()); err == nil ||
		!strings.Contains(err.Error(), "quota exceeded") {
		t.Fatalf("quota error = %v", err)
	}

	denied := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) { ctx.storage.get("a"); };
	`, ProgramOptions{Host: &fakeHost{}})
	if _, err := denied.Invoke(context.Background(), testInvocation()); err == nil {
		t.Fatal("storage without permission was accepted")
	}
}

// relaybot.engine is the sandbox engine name; relaybot.version is the same
// value kept as a deprecated alias for one milestone.
func TestRelaybotEngineNameAndVersionAlias(t *testing.T) {
	host := &fakeHost{}
	program := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			ctx.reply(relaybot.engine + ":" + relaybot.version);
		};
	`, ProgramOptions{Host: host})
	if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	calls := host.callsFor("message.send")
	if len(calls) != 1 {
		t.Fatalf("message.send calls = %d", len(calls))
	}
	var outbound protocol.Outbound
	if err := json.Unmarshal(calls[0].payload, &outbound); err != nil {
		t.Fatal(err)
	}
	if len(outbound.Segments) != 1 || outbound.Segments[0].Text != "js:js" {
		t.Fatalf("engine/version = %+v", outbound.Segments)
	}
}

func TestTopLevelExecutionTimeout(t *testing.T) {
	started := time.Now()
	program, err := DefaultEngine().Load([]byte(`while (true) {}`), ProgramOptions{
		Host:   &fakeHost{},
		Limits: pluginpkg.Limits{TimeoutMs: 100},
	})
	if err == nil {
		_ = program.Close(context.Background())
		t.Fatal("top-level infinite loop was accepted")
	}
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("top-level error = %v, want timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("top-level interrupt took %s", elapsed)
	}
}

func TestReloadReplaysConfigUnderTimeout(t *testing.T) {
	program := loadTestProgram(t, `
		relaybot.onConfig = function (config) { while (true) {} };
	`, ProgramOptions{Host: &fakeHost{}, Limits: pluginpkg.Limits{TimeoutMs: 100}})
	js, ok := program.(*jsProgram)
	if !ok {
		t.Fatalf("program type = %T", program)
	}
	js.mu.Lock()
	js.config = json.RawMessage(`{"token":"abc"}`)
	js.mu.Unlock()
	started := time.Now()
	err := js.reload()
	if err == nil || !errors.Is(err, ErrTimeout) {
		t.Fatalf("reload replay error = %v, want timeout", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("onConfig replay interrupt took %s", elapsed)
	}
}

func TestInvocationTimeoutInterruptsScript(t *testing.T) {
	program := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			while (true) {}
		};
	`, ProgramOptions{Host: &fakeHost{}, Limits: pluginpkg.Limits{TimeoutMs: 100}})
	started := time.Now()
	_, err := program.Invoke(context.Background(), testInvocation())
	if err == nil || !errors.Is(err, ErrTimeout) {
		t.Fatalf("timeout error = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("interrupt took %s", elapsed)
	}
}

func TestMediaDownloadAndUpload(t *testing.T) {
	host := &fakeHost{
		blobs: map[string][]byte{"blob_in": []byte("hello")},
		responses: map[string]json.RawMessage{
			"media.put": json.RawMessage(`{"blobId":"blob_uploaded"}`),
		},
	}
	encoded := base64.StdEncoding.EncodeToString([]byte("payload"))
	program := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			var data = ctx.media.download("blob_in");
			var put = ctx.media.put("`+encoded+`", {mime: "text/plain"});
			ctx.reply(data.data + ":" + put.blobId);
		};
	`, ProgramOptions{Host: host})
	if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if len(host.callsFor("media.put")) != 1 {
		t.Fatalf("media.put calls = %d", len(host.callsFor("media.put")))
	}
	var outbound protocol.Outbound
	if err := json.Unmarshal(host.callsFor("message.send")[0].payload, &outbound); err != nil {
		t.Fatal(err)
	}
	want := base64.StdEncoding.EncodeToString([]byte("hello")) + ":blob_uploaded"
	if outbound.Segments[0].Text != want {
		t.Fatalf("reply = %q, want %q", outbound.Segments[0].Text, want)
	}
}

func TestHTTPFetchHonoursAllowlist(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test", "yes")
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()
	host := &fakeHost{}
	program := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			var response = ctx.http.fetch({url: "`+server.URL+`", method: "GET"});
			ctx.reply(response.status + ":" + response.body + ":" + response.headers["X-Test"]);
		};
	`, ProgramOptions{
		Host:        host,
		Permissions: pluginpkg.Permissions{Network: []string{"127.0.0.1"}},
	})
	if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	var outbound protocol.Outbound
	if err := json.Unmarshal(host.callsFor("message.send")[0].payload, &outbound); err != nil {
		t.Fatal(err)
	}
	if outbound.Segments[0].Text != "200:ok:yes" {
		t.Fatalf("reply = %q", outbound.Segments[0].Text)
	}

	blocked := loadTestProgram(t, `
		relaybot.onMessage = function (ctx) {
			ctx.http.fetch({url: "https://not-allowed.example"});
		};
	`, ProgramOptions{Host: &fakeHost{}})
	if _, err := blocked.Invoke(context.Background(), testInvocation()); err == nil ||
		!strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("blocked fetch error = %v", err)
	}
}

func TestNetworkPolicyHostMatching(t *testing.T) {
	policy, err := ParseNetworkPolicy([]string{"api.example.com", "example.com:8443", "10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		host string
		port string
		want bool
	}{
		{"api.example.com", "443", true},
		{"API.EXAMPLE.COM", "8443", true},
		{"example.com", "443", false},
		{"example.com", "8443", true},
		{"10.0.0.5", "443", true},
		{"other.example.com", "443", false},
	}
	for _, test := range cases {
		if got := policy.Allows(test.host, test.port); got != test.want {
			t.Errorf("Allows(%q,%q) = %v, want %v", test.host, test.port, got, test.want)
		}
	}
	if _, err := policy.validateURL("http://api.example.com/"); err == nil {
		t.Fatal("plain HTTP to a public host was accepted")
	}
	if _, err := policy.validateURL("https://10.0.0.5/"); err != nil {
		t.Fatalf("allowlisted HTTPS address rejected: %v", err)
	}
	if _, err := policy.validateURL("https://user:" + "secret" + "@api.example.com/"); err == nil {
		t.Fatal("URL credentials were accepted")
	}
}

func TestOnRecallFallbackAndHandler(t *testing.T) {
	host := &fakeHost{}
	program := loadTestProgram(t, `
		relaybot.onRecall = function (ctx) { ctx.log("warn", "recalled " + ctx.message.id); };
	`, ProgramOptions{Host: host})
	invocation := testInvocation()
	invocation.Kind = protocol.InvokeRecall
	invocation.Recall = &protocol.RecallNotice{Message: invocation.Message}
	if _, err := program.Invoke(context.Background(), invocation); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	host.mu.Lock()
	logs := append([]string(nil), host.logs...)
	host.mu.Unlock()
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "warn:") {
		t.Fatalf("logs = %+v", logs)
	}
}

func TestContextErrorsExposeStableCodes(t *testing.T) {
	readLog := func(t *testing.T, host *fakeHost) string {
		t.Helper()
		host.mu.Lock()
		defer host.mu.Unlock()
		if len(host.logs) != 1 {
			t.Fatalf("logs = %+v", host.logs)
		}
		return strings.TrimPrefix(host.logs[0], "info:")
	}

	t.Run("argument error is invalid_args", func(t *testing.T) {
		host := &fakeHost{}
		program := loadTestProgram(t, `
			relaybot.onMessage = function (ctx) {
				try { ctx.reply(); } catch (e) { ctx.log("info", e.code + "|" + e.message); }
			};
		`, ProgramOptions{Host: host})
		if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
			t.Fatalf("invoke: %v", err)
		}
		if got := readLog(t, host); got != "invalid_args|ctx.reply: text or segments are required" {
			t.Fatalf("log = %q", got)
		}
	})

	t.Run("host permission error keeps one prefix", func(t *testing.T) {
		// The wire round trip is where the prefix used to be doubled.
		hostErr := protocol.FromError(fmt.Errorf("%w: host service message.send is not granted",
			channel.ErrPermission)).AsError()
		host := &fakeHost{errs: map[string]error{"message.send": hostErr}}
		program := loadTestProgram(t, `
			relaybot.onMessage = function (ctx) {
				try { ctx.reply("x"); } catch (e) { ctx.log("info", e.code + "|" + e.message); }
			};
		`, ProgramOptions{Host: host})
		if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
			t.Fatalf("invoke: %v", err)
		}
		got := readLog(t, host)
		if !strings.HasPrefix(got, "permission_denied|") {
			t.Fatalf("log = %q, want permission_denied", got)
		}
		if count := strings.Count(got, "channel permission denied"); count != 1 {
			t.Fatalf("log = %q, sentinel appears %d times, want 1", got, count)
		}
	})

	t.Run("network policy denial is network_blocked", func(t *testing.T) {
		host := &fakeHost{}
		program := loadTestProgram(t, `
			relaybot.onMessage = function (ctx) {
				try { ctx.http.fetch({ url: "https://example.com" }); }
				catch (e) { ctx.log("info", e.code); }
			};
		`, ProgramOptions{Host: host})
		if _, err := program.Invoke(context.Background(), testInvocation()); err != nil {
			t.Fatalf("invoke: %v", err)
		}
		if got := readLog(t, host); got != "network_blocked" {
			t.Fatalf("log = %q", got)
		}
	})
}

func TestResponseLimitClampsManifestValue(t *testing.T) {
	if got := responseLimit(pluginpkg.Limits{}); got != defaultResponseBytes {
		t.Fatalf("default = %d", got)
	}
	if got := responseLimit(pluginpkg.Limits{MaxResponseBytes: maxResponseBytes + 1}); got != maxResponseBytes {
		t.Fatalf("oversized = %d, want %d", got, maxResponseBytes)
	}
	if got := responseLimit(pluginpkg.Limits{MaxResponseBytes: 4096}); got != 4096 {
		t.Fatalf("explicit = %d", got)
	}
}
