package web

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
)

// The panel's own scripts and markup, checked the way the browser QA found
// problems: the complex-field editor reads its schema from the child holder, the
// scope boxes tell the confirm dialog which permission they widen, the version
// mismatch wording promises nothing, and the message rows accept both key
// shapes the host may have stored.

func readAsset(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("assets", name))
	if err != nil {
		t.Fatalf("read asset %s: %v", name, err)
	}
	return string(raw)
}

func readTemplate(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("templates", name))
	if err != nil {
		t.Fatalf("read template %s: %v", name, err)
	}
	return string(raw)
}

// The complex-field editor must read the schema and value from the holder div.
// Reading them from the fieldset itself silently yields null and drops every
// array/object field into the JSON editor with a "missing schema" error.
func TestComplexFieldEditorReadsSchemaFromHolder(t *testing.T) {
	script := readAsset(t, "plugins.js")
	if strings.Contains(script, `field.getAttribute("data-complex-schema")`) ||
		strings.Contains(script, `field.getAttribute("data-complex-value")`) {
		t.Fatal("plugins.js reads the complex schema/value from the fieldset instead of the holder div")
	}
	for _, want := range []string{
		`field.querySelector("[data-complex-schema]")`,
		`field.querySelector("[data-complex-value]")`,
		"function fieldSchema(field)",
		"function valueText(field)",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("plugins.js missing %q", want)
		}
	}
}

// An object without declared properties has no controls to offer, so it must
// open in the JSON editor instead of rendering an empty fieldset.
func TestComplexFieldEditorRejectsPropertylessObject(t *testing.T) {
	script := readAsset(t, "plugins.js")
	if !strings.Contains(script, "这个对象没有声明字段，只能用 JSON 编辑") {
		t.Fatal("plugins.js does not send a property-less object to the JSON editor")
	}
}

// The two scope boxes widen different permissions, so the confirm dialog has to
// name the one being widened.
func TestScopeFormsAreDistinguishableForTheConfirmDialog(t *testing.T) {
	template := readTemplate(t, "plugins.html")
	if !strings.Contains(template, `data-scope-kind="read"`) || !strings.Contains(template, `data-scope-kind="send"`) {
		t.Fatal("plugins.html does not mark the read and send scope forms")
	}
	script := readAsset(t, "plugins.js")
	for _, want := range []string{
		`form.getAttribute("data-scope-kind") === "send"`,
		"消息发送权限",
		"数据读取权限",
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("plugins.js scope confirm missing %q", want)
		}
	}
}

// The version mismatch badge only reports a fact now: an external process whose
// version differs from the install record. Nothing may promise that the host
// will reconcile it.
func TestVersionMismatchWordingPromisesNothing(t *testing.T) {
	template := readTemplate(t, "plugins.html")
	if !strings.Contains(template, "在线版本与安装版本不一致，当前为外部进程") {
		t.Fatal("plugins.html does not state the version mismatch factually")
	}
	for _, forbidden := range []string{"版本冲突", "自动对齐", "自动处理", "宿主会处理", "宿主会对齐"} {
		if strings.Contains(template, forbidden) || strings.Contains(readAsset(t, "plugins.js"), forbidden) {
			t.Fatalf("version mismatch wording still contains %q", forbidden)
		}
	}
}

// An installed package with no runner cannot be started from the panel, so the
// button is disabled with an explanation instead of failing on click.
func TestOfflineStartButtonIsDisabledWithoutRunner(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginController(&offlineInstallController{})
	server.SetPluginSource(func() []PluginView { return nil })

	body := page(t, server, "/plugins")
	for _, want := range []string{
		`action="/plugins/demo/start"`,
		"disabled",
		`title="需要本机 runner 才能启动，请手动启动插件进程"`,
		"本机 runner 不可用",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("offline card without runner missing %q", want)
		}
	}
}

// offlineInstallController reports one installed, offline package and no runner.
type offlineInstallController struct {
	fakePluginController
}

func (offlineInstallController) ListInstalled(context.Context) ([]PluginInstallView, error) {
	return []PluginInstallView{{
		ID: "demo", DisplayName: "示例", Version: "1.0.0", InstalledAt: time.Now(),
	}}, nil
}

func (offlineInstallController) RunnerConfigured() bool { return false }

// The message rows render mentions, the reply reference and the complete quote
// from data attributes. The host may have stored the JSON with wire keys or with
// Go field names, so the script has to accept both.
func TestMessageExtrasScriptAcceptsBothKeyShapes(t *testing.T) {
	script := readAsset(t, "messages.js")
	for _, want := range []string{
		`field(actor, "name", "Name")`,
		`field(actor, "id", "ID")`,
		`field(quote, "sender", "Sender")`,
		`field(quote, "segments", "Segments")`,
		`field(ref, "id", "ID")`,
		`field(segment, "text", "Text")`,
		`field(segment, "media", "Media")`,
		`field(media, "blobId", "BlobID")`,
		`field(media, "url", "URL")`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("messages.js missing %q", want)
		}
	}
	// The quote is untrusted adapter content: it may only ever be written with
	// textContent, never as markup.
	for _, forbidden := range []string{"innerHTML", "insertAdjacentHTML", "outerHTML"} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("messages.js uses %s", forbidden)
		}
	}
}

// The rendered attributes must survive html/template escaping as parseable JSON,
// and the injected probe must stay inert markup-free text.
func TestMessageExtrasRenderAsEscapedJSONAttributes(t *testing.T) {
	server := newTestServer(t)
	const probe = `<img src=x onerror="window.__xss=1">`
	quote, err := json.Marshal(map[string]any{
		"Ref":    map[string]any{"ChannelID": "qa:msg", "ID": "qa:msg/m0"},
		"Sender": map[string]any{"ChannelID": "qa:msg", "ID": "qa:msg/u0", "Name": "王五 " + probe},
		"Segments": []any{map[string]any{
			"Type": "text", "Text": "被引用的内容 " + probe,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mentions, err := json.Marshal([]any{map[string]any{
		"ChannelID": "qa:msg", "ID": "qa:msg/u2", "Name": "李四 " + probe,
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, _, err := server.store.SaveMessage(t.Context(), domain.Message{
		ChannelID: "qa:msg", ConversationID: "qa:msg/conv-1", SenderID: "qa:msg/u1",
		ExternalID: "qa:msg/m1", EventID: "qa-ev-1",
		Body: "第一条消息 " + probe, Direction: domain.DirectionInbound, Timestamp: now,
		MentionsJSON: string(mentions), QuoteJSON: string(quote), ReplyToID: "qa:msg/m0",
	}); err != nil {
		t.Fatalf("save message: %v", err)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages"))
	if recorder.Code != 200 {
		t.Fatalf("messages status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "data-message-extra") {
		t.Fatal("messages page did not render the extras container")
	}
	// The probe must never appear as live markup: the only place the literal
	// "<img" may occur is inside an attribute value, where html/template has
	// already escaped the angle bracket.
	if strings.Contains(body, "<img src=x") {
		t.Fatal("a stored probe reached the page as an unescaped tag")
	}
	if !strings.Contains(body, "&lt;img src=x") {
		t.Fatal("the probe text was not rendered as escaped text")
	}
	if !strings.Contains(body, "/assets/messages.js") {
		t.Fatal("messages page does not load messages.js")
	}
}
