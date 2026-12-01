package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/chatroom"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/contact"
	sdkmessage "github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"

	"relaybot/internal/domain"
)

type fakeMessages struct {
	image    []byte
	download int
	sent     []byte
	target   string
}

func (f *fakeMessages) SendText(context.Context, string, string, []string) (*sdkmessage.SendResult, error) {
	return nil, fmt.Errorf("unexpected SendText")
}

func (f *fakeMessages) SendApp(context.Context, string, sdkmessage.App) (*sdkmessage.SendResult, error) {
	return nil, fmt.Errorf("unexpected SendApp")
}

func (f *fakeMessages) SendMedia(_ context.Context, target string, upload sdkmessage.Upload) (*sdkmessage.SendResult, error) {
	data, err := io.ReadAll(upload.Reader)
	if err != nil {
		return nil, err
	}
	f.sent = data
	f.target = target
	return &sdkmessage.SendResult{Type: sdkmessage.TypeImage}, nil
}

func (f *fakeMessages) Forward(context.Context, string, sdkmessage.Message) (*sdkmessage.SendResult, error) {
	return nil, fmt.Errorf("unexpected Forward")
}

func (f *fakeMessages) Revoke(context.Context, sdkmessage.SendResult) error { return nil }

func (f *fakeMessages) Download(_ context.Context, source sdkmessage.Message) (io.ReadCloser, error) {
	f.download++
	if !bytes.Contains(source.Raw, []byte("refermsg")) {
		return nil, sdk.NewError(sdk.CategoryNotFound, "messages.download", "message does not contain a downloadable image")
	}
	return io.NopCloser(bytes.NewReader(f.image)), nil
}

type fakeRooms struct{}

func (fakeRooms) Get(context.Context, string) (*chatroom.Chatroom, error) {
	return &chatroom.Chatroom{Name: "测试群"}, nil
}

func (fakeRooms) Members(context.Context, string) ([]chatroom.Member, error) { return nil, nil }

type failingRooms struct{}

func (failingRooms) Get(context.Context, string) (*chatroom.Chatroom, error) {
	return nil, fmt.Errorf("rooms unavailable")
}

func (failingRooms) Members(context.Context, string) ([]chatroom.Member, error) {
	return nil, fmt.Errorf("rooms unavailable")
}

type fakeReply struct{ texts []string }

func (r *fakeReply) Text(_ context.Context, text string) error {
	r.texts = append(r.texts, text)
	return nil
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 20, 16))
	for x := 0; x < 20; x++ {
		for y := 0; y < 16; y++ {
			img.Set(x, y, color.RGBA{R: uint8(x * 8), G: uint8(y * 8), B: 90, A: 255})
		}
	}
	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func newTestArchive(t *testing.T, messages *fakeMessages) *Archive {
	t.Helper()
	data := memoryData{root: t.TempDir()}
	archive := New()
	archive.Host = &plugin.Host{Data: data, Messages: messages, Rooms: fakeRooms{}}
	return archive
}

func quotedRaw() json.RawMessage {
	return json.RawMessage([]byte(`{"content":"<msg><refermsg><type>3</type><content>&lt;msg&gt;&lt;img cdnbigimgurl=\"https://cdn.example.com/a.jpg\"/&gt;&lt;/msg&gt;</content></refermsg></msg>"}`))
}

func keywordRequest(scope, args string) domainKeywordRequest {
	return domainKeywordRequest{Scope: scope, Args: args}
}

// domainKeywordRequest is a tiny builder so tests read clearly.
type domainKeywordRequest struct {
	Scope string
	Args  string
}

func (r domainKeywordRequest) marshal(t *testing.T) []byte {
	t.Helper()
	chatType, scope := "group", r.Scope
	if !strings.Contains(scope, "@chatroom") {
		chatType = "private"
	}
	payload := map[string]any{
		"version": "1", "trace_id": "trace", "plugin_id": "archive",
		"keyword": "史官", "arguments": r.Args,
		"conversation": map[string]any{"id": scope, "chat_type": chatType},
		"sender":       map[string]any{"id": "wxid_sender", "name": "张三"},
		"message":      map[string]any{"id": "42", "type": "49", "text": "史官 " + r.Args, "raw": json.RawMessage(quotedRaw())},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestKeywordRecordThenQuery(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	ctx := context.Background()

	result, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 风景 夏天").marshal(t))
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	decision := decodeDecision(t, result.Payload)
	if decision.Action != "reply" || !strings.Contains(decision.Text, "已提交审批记录") {
		t.Fatalf("record decision = %+v", decision)
	}
	if !decision.Quote {
		t.Fatal("archive prompts must quote the triggering message")
	}
	store, err := archive.archiveStore()
	if err != nil {
		t.Fatal(err)
	}
	pending := store.Pending("room@chatroom")
	if len(pending) != 1 || len(pending[0].Tags) != 2 {
		t.Fatalf("pending = %+v", pending)
	}

	// Pending entries are invisible to queries.
	result, err = archive.handleKeyword(ctx, keywordRequest("room@chatroom", "风景").marshal(t))
	if err != nil {
		t.Fatal(err)
	}
	if decision := decodeDecision(t, result.Payload); !strings.Contains(decision.Text, "没有记录") {
		t.Fatalf("query before approval = %+v", decision)
	}

	if _, err := store.Decide(pending[0].ID, statusApproved, "admin"); err != nil {
		t.Fatal(err)
	}
	result, err = archive.handleKeyword(ctx, keywordRequest("room@chatroom", "风景").marshal(t))
	if err != nil {
		t.Fatal(err)
	}
	if decision := decodeDecision(t, result.Payload); decision.Action != "silent" {
		t.Fatalf("query decision = %+v", decision)
	}
	if len(messages.sent) == 0 {
		t.Fatal("no image was sent")
	}
	if messages.target != "room@chatroom" {
		t.Fatalf("sent to %q", messages.target)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(messages.sent))
	if err != nil || format != "png" {
		t.Fatalf("sent image = %s, %v", format, err)
	}
	if config.Width != canvasWidth {
		t.Fatalf("sent image width = %d", config.Width)
	}
}

func TestKeywordRecordRequiresQuote(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	payload := map[string]any{
		"keyword": "史官", "arguments": "记录 风景",
		"conversation": map[string]any{"id": "room@chatroom", "chat_type": "group"},
		"sender":       map[string]any{"id": "wxid_sender", "name": "张三"},
		"message":      map[string]any{"id": "1", "raw": json.RawMessage(`{"content":"plain text"}`)},
	}
	encoded, _ := json.Marshal(payload)
	result, err := archive.handleKeyword(context.Background(), encoded)
	if err != nil {
		t.Fatal(err)
	}
	decision := decodeDecision(t, result.Payload)
	if !strings.Contains(decision.Text, "请引用一张图片") {
		t.Fatalf("decision = %+v", decision)
	}
}

// The SDK's wire conversion rejects a zero timestamp before the host is
// called, which looks like a download failure to the user.
func TestQuotedDownloadMessageHasTimestamp(t *testing.T) {
	message := quotedDownloadMessage(json.RawMessage(`{"content":"<msg><refermsg></refermsg></msg>"}`))
	if message.Timestamp.IsZero() {
		t.Fatal("download message must carry a non-zero timestamp")
	}
	if message.Type != sdkmessage.TypeImage || len(message.Raw) == 0 {
		t.Fatalf("message = %+v", message)
	}
}

func TestKeywordsAreScopedToConversation(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	ctx := context.Background()
	if _, err := archive.handleKeyword(ctx, keywordRequest("room-a@chatroom", "记录 风景").marshal(t)); err != nil {
		t.Fatal(err)
	}
	store, _ := archive.archiveStore()
	entry := store.Pending("room-a@chatroom")[0]
	if _, err := store.Decide(entry.ID, statusApproved, "admin"); err != nil {
		t.Fatal(err)
	}
	result, err := archive.handleKeyword(ctx, keywordRequest("room-b@chatroom", "风景").marshal(t))
	if err != nil {
		t.Fatal(err)
	}
	if decision := decodeDecision(t, result.Payload); !strings.Contains(decision.Text, "没有记录") {
		t.Fatalf("cross-room query leaked data: %+v", decision)
	}
}

func TestCommandApproveAndReject(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	ctx := context.Background()
	if _, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 风景").marshal(t)); err != nil {
		t.Fatal(err)
	}
	store, _ := archive.archiveStore()
	entry := store.Pending("room@chatroom")[0]

	invocation := command.Invocation{
		Tokens: []string{"sg", "y", entry.ID},
		Message: &sdkmessage.Message{
			ID: 10, Type: sdkmessage.TypeText,
			Sender: contact.Contact{Username: "room@chatroom", Kind: contact.KindRoom},
			Member: &chatroom.Member{Username: "wxid_admin", DisplayName: "管理员"},
		},
		Owner: true,
	}
	reply := &fakeReply{}
	if err := (SGYesCommand{}).Run(command.WithInvocation(ctx, invocation), archive, reply); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if len(reply.texts) != 1 || !strings.Contains(reply.texts[0], "已同意 1 条") {
		t.Fatalf("reply = %+v", reply.texts)
	}
	if ok, _ := store.Get(entry.ID); ok.Status != statusApproved || ok.DecidedBy != "管理员" {
		t.Fatalf("entry = %+v", ok)
	}

	if _, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 其他").marshal(t)); err != nil {
		t.Fatal(err)
	}
	reply = &fakeReply{}
	if err := (SGNoCommand{All: true}).Run(command.WithInvocation(ctx, invocation), archive, reply); err != nil {
		t.Fatalf("reject: %v", err)
	}
	if len(reply.texts) != 1 || !strings.Contains(reply.texts[0], "已拒绝 1 条") {
		t.Fatalf("reply = %+v", reply.texts)
	}
	if pending := store.Pending("room@chatroom"); len(pending) != 0 {
		t.Fatalf("pending after reject = %+v", pending)
	}
}

func TestAdminConsoleActions(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	ctx := context.Background()
	if _, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 风景").marshal(t)); err != nil {
		t.Fatal(err)
	}
	store, _ := archive.archiveStore()
	entry := store.Pending("room@chatroom")[0]

	scopes := adminAction(t, archive, ctx, `{"version":"1","action":"scopes"}`)
	if !scopes.OK || len(scopes.Scopes) != 1 || scopes.Scopes[0].Pending != 1 {
		t.Fatalf("scopes = %+v", scopes)
	}
	if len(scopes.Tags) != 1 || scopes.Tags[0].Name != "风景" || scopes.Tags[0].Count != 1 {
		t.Fatalf("tags = %+v", scopes.Tags)
	}

	entries := adminAction(t, archive, ctx, `{"version":"1","action":"entries"}`)
	if !entries.OK || entries.Total != 1 || len(entries.Entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	view := entries.Entries[0]
	if view.ID != entry.ID || view.Asset != entry.ImageBlob || view.Thumb != entry.ThumbBlob {
		t.Fatalf("entry view = %+v", view)
	}
	if view.Scope != "room@chatroom" || view.Status != statusPending {
		t.Fatalf("entry view = %+v", view)
	}
	if view.SenderID != "wxid_sender" {
		t.Fatalf("entry view sender = %q", view.SenderID)
	}

	approved := adminAction(t, archive, ctx, `{"version":"1","action":"approve","id":"`+entry.ID+`","actor":"alice"}`)
	if !approved.OK || approved.Changed != 1 {
		t.Fatalf("approve = %+v", approved)
	}
	updated, ok := store.Get(entry.ID)
	if !ok || updated.Status != statusApproved || updated.DecidedBy != "alice" || updated.DecidedAt.IsZero() {
		t.Fatalf("approved entry = %+v", updated)
	}

	tagged := adminAction(t, archive, ctx, `{"version":"1","action":"tags","id":"`+entry.ID+`","tags":["夏天","海边"],"actor":"alice"}`)
	if !tagged.OK || !strings.Contains(tagged.Message, "夏天") {
		t.Fatalf("tags response = %+v", tagged)
	}
	if got, _ := store.Get(entry.ID); strings.Join(got.Tags, ",") != "夏天,海边" || got.UpdatedBy != "alice" {
		t.Fatalf("tagged entry = %+v", got)
	}

	deleted := adminAction(t, archive, ctx, `{"version":"1","action":"delete","id":"`+entry.ID+`"}`)
	if !deleted.OK || deleted.Changed != 1 {
		t.Fatalf("delete response = %+v", deleted)
	}
	if _, ok := store.Get(entry.ID); ok {
		t.Fatal("approved entry should be deletable")
	}
}

func TestAdminBatchActions(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	ctx := context.Background()
	for index := 0; index < 3; index++ {
		if _, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 风景").marshal(t)); err != nil {
			t.Fatal(err)
		}
	}
	store, _ := archive.archiveStore()
	pending := store.Pending("room@chatroom")
	if len(pending) != 3 {
		t.Fatalf("pending = %d", len(pending))
	}
	body := fmt.Sprintf(`{"version":"1","action":"approve","ids":["%s","%s"],"actor":"console"}`,
		pending[0].ID, pending[1].ID)
	approved := adminAction(t, archive, ctx, body)
	if !approved.OK || approved.Changed != 2 || approved.Skipped != 0 {
		t.Fatalf("batch approve = %+v", approved)
	}
	if left := store.Pending("room@chatroom"); len(left) != 1 || left[0].ID != pending[2].ID {
		t.Fatalf("pending after batch = %+v", left)
	}

	body = fmt.Sprintf(`{"version":"1","action":"delete","ids":["%s","missing"],"actor":"console"}`, pending[0].ID)
	deleted := adminAction(t, archive, ctx, body)
	if !deleted.OK || deleted.Changed != 1 || deleted.Skipped != 1 {
		t.Fatalf("batch delete = %+v", deleted)
	}
	if _, ok := store.Get(pending[0].ID); ok {
		t.Fatal("deleted entry still present")
	}
}

func TestAdminUIRendersWorkbench(t *testing.T) {
	messages := &fakeMessages{image: testPNG(t)}
	archive := newTestArchive(t, messages)
	ctx := context.Background()
	if _, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 风景 夏天").marshal(t)); err != nil {
		t.Fatal(err)
	}
	store, _ := archive.archiveStore()
	first := store.Pending("room@chatroom")[0]
	if _, err := store.Decide(first.ID, statusApproved, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := archive.handleKeyword(ctx, keywordRequest("room@chatroom", "记录 风景").marshal(t)); err != nil {
		t.Fatal(err)
	}

	ui := adminAction(t, archive, ctx, `{"version":"1","action":"ui","query":"scope=room%40chatroom"}`)
	if !ui.OK || ui.HTML == "" {
		t.Fatalf("ui response = %+v", ui)
	}
	for _, marker := range []string{
		"史官档案", "风景", "夏天", "测试群", "批量批准", "批量拒绝",
		`data-pui-id="`, "/plugins/archive/console/asset?path=", "待审批", "已入库",
	} {
		if !strings.Contains(ui.HTML, marker) {
			t.Fatalf("ui HTML does not contain %q", marker)
		}
	}
	if strings.Contains(ui.HTML, "会话概览") || strings.Contains(ui.HTML, `class="stat"`) {
		t.Fatal("workbench must not repeat stats or the scope table")
	}
	if got := strings.Count(ui.HTML, `class="pui-card"`); got != 2 {
		t.Fatalf("rendered cards = %d", got)
	}
}

func TestAdminUIEscapesUntrustedContent(t *testing.T) {
	archive := newTestArchive(t, &fakeMessages{image: testPNG(t)})
	store, _ := archive.archiveStore()
	entry := Entry{
		ID: "evil1", Scope: "room@chatroom", ChatType: domain.ChatGroup,
		ScopeTitle: `<script>alert("scope")</script>`,
		Tags:       []string{`<img src=x onerror=alert(1)>`},
		Status:     statusPending,
		SenderID:   "wxid_x", SenderName: `<script>alert("sender")</script>`,
		ImageType: "image/png", CreatedAt: time.Now(),
	}
	if err := store.Add(entry, testPNG(t), nil); err != nil {
		t.Fatal(err)
	}
	ui := adminAction(t, archive, context.Background(), `{"version":"1","action":"ui"}`)
	if !ui.OK || ui.HTML == "" {
		t.Fatalf("ui response = %+v", ui)
	}
	for _, raw := range []string{`<script>alert(`, `<img src=x`} {
		if strings.Contains(ui.HTML, raw) {
			t.Fatalf("unescaped content %q leaked into the workbench", raw)
		}
	}
	if !strings.Contains(ui.HTML, "&lt;script&gt;alert") {
		t.Fatal("expected escaped script text")
	}
}

func TestAdminUIFallsBackToIDs(t *testing.T) {
	archive := newTestArchive(t, &fakeMessages{image: testPNG(t)})
	archive.Host.Rooms = failingRooms{}
	store, _ := archive.archiveStore()
	entry := Entry{
		ID: "plain1", Scope: "room@chatroom", ChatType: domain.ChatGroup,
		Tags: []string{"风景"}, Status: statusPending,
		SenderID: "wxid_unknown", ImageType: "image/png", CreatedAt: time.Now(),
	}
	if err := store.Add(entry, testPNG(t), nil); err != nil {
		t.Fatal(err)
	}
	ui := adminAction(t, archive, context.Background(), `{"version":"1","action":"ui"}`)
	if !ui.OK || ui.HTML == "" {
		t.Fatalf("ui response = %+v", ui)
	}
	for _, marker := range []string{"room@chatroom", "wxid_unknown"} {
		if !strings.Contains(ui.HTML, marker) {
			t.Fatalf("expected fallback ID %q in HTML", marker)
		}
	}
}

func TestAdminUIRespectsPageSize(t *testing.T) {
	archive := newTestArchive(t, &fakeMessages{image: testPNG(t)})
	store, _ := archive.archiveStore()
	image := testPNG(t)
	for index := 0; index < 30; index++ {
		entry := Entry{
			ID: fmt.Sprintf("bulk%02d", index), Scope: "room@chatroom", ChatType: domain.ChatGroup,
			Tags: []string{"风景"}, Status: statusPending, SenderID: "wxid_sender",
			SenderName: "张三", ImageType: "image/png", CreatedAt: time.Now(),
		}
		if err := store.Add(entry, image, nil); err != nil {
			t.Fatal(err)
		}
	}
	ui := adminAction(t, archive, context.Background(), `{"version":"1","action":"ui"}`)
	if !ui.OK || ui.HTML == "" {
		t.Fatalf("ui response = %+v", ui)
	}
	if got := strings.Count(ui.HTML, `class="pui-card"`); got != consolePageSize {
		t.Fatalf("rendered cards = %d, want %d", got, consolePageSize)
	}
	if len(ui.HTML) >= maxAdminHTMLBytes {
		t.Fatalf("ui HTML = %d bytes", len(ui.HTML))
	}
}

func adminAction(t *testing.T, archive *Archive, ctx context.Context, body string) domain.AdminResponse {
	t.Helper()
	result, err := archive.handleAdmin(ctx, []byte(body))
	if err != nil {
		t.Fatalf("admin %s: %v", body, err)
	}
	return decodeAdmin(t, result.Payload)
}

func decodeDecision(t *testing.T, payload []byte) domainDecision {
	t.Helper()
	var decision domainDecision
	if err := json.Unmarshal(payload, &decision); err != nil {
		t.Fatalf("decode decision: %v", err)
	}
	return decision
}

type domainDecision struct {
	Action string `json:"action"`
	Text   string `json:"text"`
	Quote  bool   `json:"quote"`
}

func decodeAdmin(t *testing.T, payload []byte) domain.AdminResponse {
	t.Helper()
	var response domain.AdminResponse
	if err := json.Unmarshal(payload, &response); err != nil {
		t.Fatalf("decode admin: %v", err)
	}
	return response
}
