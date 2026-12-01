package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relaybot/channel"
	"relaybot/internal/channelhub"
	"relaybot/internal/channelstatus"
	"relaybot/internal/config"
	"relaybot/internal/directory"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/store"
)

func TestConversationViewCarriesRoomName(t *testing.T) {
	view := conversationView(Inbound{
		ChatType: domain.ChatGroup, RoomID: "room@chatroom", RoomName: "测试群",
	}, true)
	if view.ID != "room@chatroom" || view.Title != "测试群" {
		t.Fatalf("conversation view = %+v", view)
	}
}

func TestConversationViewPrivateOmitsTitle(t *testing.T) {
	view := conversationView(Inbound{ChatType: domain.ChatPrivate, SenderID: "wxid_friend"}, false)
	if view.ID != "wxid_friend" || view.Title != "" {
		t.Fatalf("conversation view = %+v", view)
	}
}

type fakeRunner struct {
	mu         sync.Mutex
	capCalls   []pluginabi.CapabilityRequest
	cmdCalls   []pluginabi.Invocation
	capResult  []byte
	capResults [][]byte
	capFunc    func(pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error)
	gate       chan struct{}
	entered    chan struct{}
}

func (f *fakeRunner) Call(ctx context.Context, _ string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error) {
	f.mu.Lock()
	f.capCalls = append(f.capCalls, request)
	if f.capFunc != nil {
		handler := f.capFunc
		f.mu.Unlock()
		return handler(request)
	}
	payload := f.capResult
	if len(f.capResults) > 0 {
		payload = f.capResults[0]
		f.capResults = f.capResults[1:]
	}
	gate, entered := f.gate, f.entered
	f.mu.Unlock()
	if gate != nil {
		if entered != nil {
			select {
			case entered <- struct{}{}:
			default:
			}
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return pluginabi.CapabilityResult{}, ctx.Err()
		}
	}
	return pluginabi.CapabilityResult{ContentType: "application/json", Payload: payload}, nil
}

func (f *fakeRunner) CallCommand(_ context.Context, _ string, invocation pluginabi.Invocation) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmdCalls = append(f.cmdCalls, invocation)
	return nil
}

type fakeSender struct {
	mu      sync.Mutex
	id      channel.ChannelID
	account channel.Account
	sent    []channel.Outbound
}

func (s *fakeSender) ID() channel.ChannelID { return s.id }

func (s *fakeSender) Capabilities() channel.Capabilities {
	ok := channel.Capability{Support: channel.Supported}
	return channel.Capabilities{
		Send: channel.SendCapabilities{
			Text: ok, Mention: ok, Reply: ok,
			Image: ok, File: ok, Voice: ok, Video: ok,
		},
		Session: channel.SessionCapabilities{RecallOwn: ok},
	}
}

func (s *fakeSender) Account(context.Context) (channel.Account, error) { return s.account, nil }

func (s *fakeSender) Send(_ context.Context, request channel.Outbound) (channel.Receipt, error) {
	s.mu.Lock()
	s.sent = append(s.sent, request)
	count := len(s.sent)
	s.mu.Unlock()
	return channel.Receipt{
		Messages: []channel.MessageRef{{ChannelID: s.id, ID: fmt.Sprintf("sent-%d", count)}},
		SentAt:   time.Now(),
		Outcome:  channel.OutcomeSucceeded,
	}, nil
}

func (s *fakeSender) ReplyReference(message channel.Message) *channel.Outbound {
	if message.Ref.ID == "" {
		return nil
	}
	return &channel.Outbound{ReplyTo: &channel.MessageRef{ChannelID: s.id, ID: message.Ref.ID}}
}

func (s *fakeSender) sentRequests() []channel.Outbound {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]channel.Outbound(nil), s.sent...)
}

type testEnv struct {
	engine *Engine
	store  *store.Store
	runner *fakeRunner
	sender *fakeSender
	hub    *channelhub.Hub
}

type engineTestIDs struct{}

func (engineTestIDs) NormalizeGroupID(value string) string { return value }

func (engineTestIDs) IsGroupID(value string) bool {
	return strings.HasSuffix(value, "@chatroom")
}

func (engineTestIDs) IsMemberID(value string) bool {
	return strings.HasPrefix(value, "wxid_")
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	if err := st.UpsertPlugin(ctx, domain.Plugin{
		ID: "echo", Name: "回显", Version: "1.0.0", Enabled: true,
		DescriptorJSON: `{"capabilities":[{"name":"relaybot.keyword.invoke.v1"}]}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.ReplacePluginRoutes(ctx, "echo",
		[]domain.KeywordSpec{{Keyword: "echo", Alias: "回显"}},
		[]domain.CommandSpec{{
			Root: "echo", Scope: pluginabi.ScopeUser,
			SchemaJSON: `{"name":"echo","help":"回显"}`,
			Path:       []domain.CommandStep{{Name: "echo", Scope: pluginabi.ScopeUser}},
		}},
	); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	sender := &fakeSender{
		id:      "wechat:default",
		account: channel.Account{ID: "wxid_bot", Name: "机器人", Online: true},
	}
	hub, err := channelhub.New(sender)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := New(config.Config{DataDir: t.TempDir()}, st, runner, logger)
	eng.SetChannelHub(hub)
	eng.SetQuoteReference(sender.id, sender)
	eng.SetChannelAccount(sender.id, sender)
	eng.SetDirectory(directory.New(st, engineTestIDs{}))
	eng.SetRawIdentityChannels(sender.id)
	return &testEnv{engine: eng, store: st, runner: runner, sender: sender, hub: hub}
}

func mentionActors(channelID channel.ChannelID, ids []string) []channel.Actor {
	actors := make([]channel.Actor, 0, len(ids))
	for _, id := range ids {
		actors = append(actors, channel.Actor{ChannelID: channelID, ID: id})
	}
	return actors
}

func newGroupMessage(seq int, body string, remind []string) Inbound {
	timestamp := time.Unix(1700000000+int64(seq), 0)
	return Inbound{
		ChannelID:  "wechat:default",
		ExternalID: fmt.Sprintf("key-%d", seq),
		Body:       body, MessageType: "text", Timestamp: timestamp,
		ChatType: domain.ChatGroup, RoomID: "room@chatroom", RoomName: "测试群",
		SenderID: "wxid_user", SenderName: "张三",
		Mentions: mentionActors("wechat:default", remind),
	}
}

func TestKeywordReplyIsSentAndStored(t *testing.T) {
	env := newTestEnv(t)
	env.runner.capResult = []byte(`{"action":"reply","text":"回复内容"}`)
	message := newGroupMessage(1, "@机器人 echo 你好", []string{"wxid_bot"})
	if err := env.engine.handle(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	sent := env.sender.sentRequests()
	if len(sent) != 1 || len(sent[0].Segments) != 1 || sent[0].Segments[0].Text != "回复内容" ||
		sent[0].Target.ID != "room@chatroom" || sent[0].Target.ChatType != channel.ChatGroup {
		t.Fatalf("unexpected sends: %#v", sent)
	}
	if len(env.runner.capCalls) != 1 || env.runner.capCalls[0].Name != domain.CapabilityKeyword {
		t.Fatalf("unexpected capability calls: %#v", env.runner.capCalls)
	}
	var request domain.KeywordRequest
	if err := json.Unmarshal(env.runner.capCalls[0].Payload, &request); err != nil {
		t.Fatal(err)
	}
	if request.Keyword != "echo" || request.Arguments != "你好" {
		t.Fatalf("unexpected keyword request: %#v", request)
	}
	messages, err := env.store.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var outbound int
	for _, item := range messages {
		if item.Direction == domain.DirectionOutbound && item.Body == "回复内容" {
			outbound++
		}
	}
	if outbound != 1 {
		t.Fatalf("expected one outbound message, got %d (%#v)", outbound, messages)
	}
}

func TestQuotedDecisionQuotesTrigger(t *testing.T) {
	env := newTestEnv(t)
	env.runner.capResult = []byte(`{"action":"reply","text":"回复","quote":true}`)
	message := newGroupMessage(2, "@机器人 echo 你好", []string{"wxid_bot"})
	if err := env.engine.handle(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	sent := env.sender.sentRequests()
	if len(sent) != 1 || sent[0].ReplyTo == nil || sent[0].ReplyTo.ID != message.ExternalID {
		t.Fatalf("reply was not quoted: %#v", sent)
	}
}

func TestSilentDecisionIsRecordedAsIgnored(t *testing.T) {
	env := newTestEnv(t)
	env.runner.capResult = []byte(`{"action":"silent"}`)
	if err := env.engine.handle(context.Background(), newGroupMessage(3, "@机器人 echo 你好", []string{"wxid_bot"})); err != nil {
		t.Fatal(err)
	}
	if len(env.sender.sentRequests()) != 0 {
		t.Fatal("silent decision sent a message")
	}
	messages, err := env.store.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var ignored bool
	for _, item := range messages {
		if item.Ignored && item.IgnoreReason == "plugin_silent" {
			ignored = true
		}
	}
	if !ignored {
		t.Fatalf("silent decision was not recorded: %#v", messages)
	}
}

func TestGroupMessageWithoutMentionIsIgnored(t *testing.T) {
	env := newTestEnv(t)
	if err := env.engine.handle(context.Background(), newGroupMessage(4, "echo 你好", nil)); err != nil {
		t.Fatal(err)
	}
	if len(env.runner.capCalls) != 0 || len(env.sender.sentRequests()) != 0 {
		t.Fatal("an unaddressed group message woke the plugin")
	}
}

func TestSlashCommandIsDispatched(t *testing.T) {
	env := newTestEnv(t)
	if err := env.engine.handle(context.Background(), newGroupMessage(5, "@机器人 /echo 你好", []string{"wxid_bot"})); err != nil {
		t.Fatal(err)
	}
	if len(env.runner.cmdCalls) != 1 {
		t.Fatalf("command calls = %#v", env.runner.cmdCalls)
	}
}

func TestHostCommandUsesTheTypedMemberWithoutMentions(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	if err := env.store.SetSetting(ctx, "owner_ids", "wxid_owner"); err != nil {
		t.Fatal(err)
	}
	message := newGroupMessage(6, "/relaybot grant group-admin wxid_user", nil)
	message.SenderID = "wxid_owner"
	message.SenderName = "老板"
	if err := env.engine.handle(ctx, message); err != nil {
		t.Fatal(err)
	}
	roles, err := env.store.Roles(ctx, "room@chatroom", "wxid_user")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, role := range roles {
		if role == "admin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("typed member fallback stopped working: %v", roles)
	}
}

func TestLocalAdminRunsOwnerCommandButKeepsACL(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	if err := env.store.SetSetting(ctx, "owner_ids", "wxid_owner"); err != nil {
		t.Fatal(err)
	}
	if err := env.store.SetRole(ctx, "room@chatroom", "wxid_admin", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.AddACLRule(ctx, domain.ACLRule{
		PluginID: "echo", Effect: "deny", Scope: "member",
		GroupID: "room@chatroom", Subject: "wxid_admin",
	}); err != nil {
		t.Fatal(err)
	}
	message := newGroupMessage(7, "@机器人 /echo 你好", []string{"wxid_bot"})
	message.SenderID = "wxid_admin"
	message.SenderName = "群管理"
	if err := env.engine.handle(ctx, message); err != nil {
		t.Fatal(err)
	}
	if len(env.runner.cmdCalls) != 0 {
		t.Fatalf("ACL deny must still block a group admin: %#v", env.runner.cmdCalls)
	}
}

func TestRecordOutboundPersistsReply(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	now := time.Now()
	env.engine.recordOutbound(ctx, Inbound{
		ChannelID: "wechat:default", ChatType: domain.ChatGroup, RoomID: "room@chatroom",
	}, "text", "第一条回复", channel.Receipt{
		Messages: []channel.MessageRef{{ChannelID: "wechat:default", ID: "11"}}, SentAt: now,
	})
	env.engine.recordOutbound(ctx, Inbound{
		ChannelID: "wechat:default", ChatType: domain.ChatGroup, RoomID: "room@chatroom",
	}, "text", "第二条回复", channel.Receipt{
		Messages: []channel.MessageRef{{ChannelID: "wechat:default", ID: "12"}}, SentAt: now.Add(time.Second),
	})
	contextMessages, err := env.store.RecentContext(ctx, "room@chatroom", 10)
	if err != nil {
		t.Fatal(err)
	}
	var outbound []string
	for _, item := range contextMessages {
		if item.Direction == domain.DirectionOutbound {
			outbound = append(outbound, item.Text)
		}
	}
	if len(outbound) != 2 || outbound[0] != "第一条回复" || outbound[1] != "第二条回复" {
		t.Fatalf("both replies must be visible to the next turn: %#v", contextMessages)
	}
}

func TestDispatchDoesNotBlockTheStreamLoop(t *testing.T) {
	env := newTestEnv(t)
	for index := 0; index < cap(env.engine.workers); index++ {
		env.engine.workers <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		env.engine.dispatch(ctx, newGroupMessage(8, "hello", nil))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch waited for a worker slot on the event read loop")
	}
	cancel()
}

func TestEngineSinkStoresEventMessage(t *testing.T) {
	env := newTestEnv(t)
	event := channel.Event{
		ID: "99", ChannelID: "wechat:default", Type: channel.EventMessageCreated,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_user", Name: "张三"},
		Message: &channel.Message{
			Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "99"},
			Kind:     channel.MessageKindChat,
			Segments: channel.TextSegments("普通群消息"),
		},
	}
	if err := (engineSink{engine: env.engine, ctx: context.Background()}).Submit(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if stored, err := env.store.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10}); err != nil {
			t.Fatal(err)
		} else {
			for _, item := range stored {
				if item.ExternalID == "99" {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("event message was not persisted")
}

func TestSendPartsUsesChannelHubForImage(t *testing.T) {
	env := newTestEnv(t)
	delivered, err := env.engine.sendParts(context.Background(), 0, newGroupMessage(10, "@机器人 echo", []string{"wxid_bot"}),
		domain.Decision{Parts: []domain.ReplyPart{{
			Type: "image",
			URL:  "https://example.com/picture.png",
		}}})
	if err != nil {
		t.Fatal(err)
	}
	if !delivered {
		t.Fatal("send was not delivered")
	}
	sent := env.sender.sentRequests()
	if len(sent) != 1 || len(sent[0].Segments) != 1 {
		t.Fatalf("requests = %#v", sent)
	}
	segment := sent[0].Segments[0]
	if segment.Type != channel.SegmentImage || segment.Media == nil ||
		segment.Media.Source != channel.MediaSourceURL ||
		segment.Media.URL != "https://example.com/picture.png" {
		t.Fatalf("segment = %#v", segment)
	}
}

func TestRepliesRouteToInboundChannel(t *testing.T) {
	env := newTestEnv(t)
	qq := &fakeSender{
		id:      "qq:bot",
		account: channel.Account{ID: "qq_bot", Name: "QQ 机器人", Online: true},
	}
	if err := env.hub.Register(qq); err != nil {
		t.Fatal(err)
	}
	env.engine.SetQuoteReference(qq.id, qq)
	env.engine.SetChannelAccount(qq.id, qq)
	env.runner.capResult = []byte(`{"action":"reply","text":"来自 QQ"}`)

	incoming := newGroupMessage(20, "echo 你好", nil)
	incoming.ChannelID = qq.id
	incoming.MentionedBot = true
	if err := env.engine.handle(context.Background(), incoming); err != nil {
		t.Fatal(err)
	}

	sent := qq.sentRequests()
	if len(sent) != 1 {
		t.Fatalf("qq requests = %#v", sent)
	}
	if sent[0].Target.ChannelID != qq.id {
		t.Fatalf("reply target = %q", sent[0].Target.ChannelID)
	}
	if wechat := env.sender.sentRequests(); len(wechat) != 0 {
		t.Fatalf("reply leaked to WeChat: %#v", wechat)
	}
}

func TestSubmitEventDispatchesWithoutEventSource(t *testing.T) {
	env := newTestEnv(t)
	env.runner.capResult = []byte(`{"action":"reply","text":"异步回复"}`)
	event := channel.Event{
		ID:         "evt_async",
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageCreated,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_user", Name: "张三"},
		Message: &channel.Message{
			Ref:          channel.MessageRef{ChannelID: "wechat:default", ID: "m-async"},
			Segments:     channel.TextSegments("echo 异步"),
			MentionedBot: true,
		},
	}
	if err := env.engine.SubmitEvent(event); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(env.sender.sentRequests()) == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("event was not dispatched")
}

func TestExternalChannelConversationsAreNamespaced(t *testing.T) {
	env := newTestEnv(t)
	qq := &fakeSender{
		id:      "qq:bot",
		account: channel.Account{ID: "qq_bot", Name: "QQ 机器人", Online: true},
	}
	if err := env.hub.Register(qq); err != nil {
		t.Fatal(err)
	}
	env.engine.SetQuoteReference(qq.id, qq)
	env.engine.SetChannelAccount(qq.id, qq)
	env.runner.capResult = []byte(`{"action":"reply","text":"收到"}`)

	incoming := newGroupMessage(30, "echo 你好", nil)
	incoming.ChannelID = qq.id
	incoming.MentionedBot = true
	if err := env.engine.handle(context.Background(), incoming); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	if _, found, err := env.store.GetConversation(ctx, "qq:bot/room@chatroom"); err != nil || !found {
		t.Fatalf("namespaced conversation not found: found=%v err=%v", found, err)
	}
	if _, found, err := env.store.GetConversation(ctx, "room@chatroom"); err != nil || found {
		t.Fatalf("external channel leaked into the legacy conversation key: found=%v err=%v", found, err)
	}
}

func TestExternalChannelScopesHostIdentityButSendsNative(t *testing.T) {
	env := newTestEnv(t)
	qq := &fakeSender{
		id:      "qq:bot",
		account: channel.Account{ID: "qq_bot", Name: "QQ 机器人", Online: true},
	}
	if err := env.hub.Register(qq); err != nil {
		t.Fatal(err)
	}
	env.engine.SetQuoteReference(qq.id, qq)
	env.engine.SetChannelAccount(qq.id, qq)
	env.runner.capResult = []byte(`{"action":"reply","text":"收到"}`)

	incoming := newGroupMessage(31, "echo 你好", []string{"qq_bot"})
	incoming.ChannelID = qq.id
	if err := env.engine.handle(context.Background(), incoming); err != nil {
		t.Fatal(err)
	}

	if len(env.runner.capCalls) != 1 {
		t.Fatalf("capability calls = %#v", env.runner.capCalls)
	}
	var request domain.KeywordRequest
	if err := json.Unmarshal(env.runner.capCalls[0].Payload, &request); err != nil {
		t.Fatal(err)
	}
	if request.Conversation.ID != "qq:bot/room@chatroom" {
		t.Fatalf("plugin conversation = %q", request.Conversation.ID)
	}
	if request.Sender.ID != "qq:bot/wxid_user" {
		t.Fatalf("plugin sender = %q", request.Sender.ID)
	}

	sent := qq.sentRequests()
	if len(sent) != 1 || sent[0].Target.ID != "room@chatroom" {
		t.Fatalf("outbound target = %#v", sent)
	}

	messages, err := env.store.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	var inbound *domain.Message
	for index := range messages {
		if messages[index].Direction == domain.DirectionInbound && messages[index].Body == "echo 你好" {
			inbound = &messages[index]
		}
	}
	if inbound == nil {
		t.Fatalf("inbound message not stored: %#v", messages)
	}
	if inbound.SenderID != "qq:bot/wxid_user" || inbound.RoomID != "qq:bot/room@chatroom" ||
		inbound.ConversationID != "qq:bot/room@chatroom" {
		t.Fatalf("stored identity = %+v", inbound)
	}
}

func TestExternalChannelUnscopesPluginMentions(t *testing.T) {
	env := newTestEnv(t)
	qq := &fakeSender{
		id:      "qq:bot",
		account: channel.Account{ID: "qq_bot", Name: "QQ 机器人", Online: true},
	}
	if err := env.hub.Register(qq); err != nil {
		t.Fatal(err)
	}
	env.engine.SetQuoteReference(qq.id, qq)
	env.engine.SetChannelAccount(qq.id, qq)
	env.runner.capResult = []byte(`{"action":"reply","text":"收到","mentions":["qq:bot/wxid_two"]}`)

	incoming := newGroupMessage(32, "echo 你好", []string{"qq_bot"})
	incoming.ChannelID = qq.id
	incoming.MentionedBot = true
	if err := env.engine.handle(context.Background(), incoming); err != nil {
		t.Fatal(err)
	}
	sent := qq.sentRequests()
	if len(sent) != 1 || len(sent[0].Mentions) != 1 || sent[0].Mentions[0] != "wxid_two" {
		t.Fatalf("outbound mentions = %#v", sent)
	}
}

func TestAccountStatusUpdatesRegistryAndBlocksSend(t *testing.T) {
	env := newTestEnv(t)
	statuses := channelstatus.New()
	env.engine.SetChannelStatus(statuses)
	env.runner.capResult = []byte(`{"action":"reply","text":"在线回复"}`)

	if err := env.engine.SubmitEvent(channel.Event{
		ID:         "evt_status_1",
		ChannelID:  "wechat:default",
		Type:       channel.EventAccountStatus,
		OccurredAt: time.Now(),
		Account: &channel.AccountStatus{
			Account: channel.Account{ID: "wxid_bot", Name: "机器人"},
			State:   channel.AccountOffline,
			Reason:  "Core 未登录",
		},
	}); err != nil {
		t.Fatal(err)
	}
	status, ok := statuses.Get("wechat:default")
	if !ok || status.State != channel.AccountOffline || status.Reason != "Core 未登录" {
		t.Fatalf("registry status = %#v, ok=%v", status, ok)
	}

	offline := newGroupMessage(40, "echo 离线", []string{"wxid_bot"})
	if err := env.engine.handle(context.Background(), offline); err != nil {
		t.Fatal(err)
	}
	if sent := env.sender.sentRequests(); len(sent) != 0 {
		t.Fatalf("offline channel received sends: %#v", sent)
	}

	if err := env.engine.SubmitEvent(channel.Event{
		ID:         "evt_status_2",
		ChannelID:  "wechat:default",
		Type:       channel.EventAccountStatus,
		OccurredAt: time.Now(),
		Account: &channel.AccountStatus{
			Account: channel.Account{ID: "wxid_bot", Name: "机器人", Online: true},
			State:   channel.AccountOnline,
		},
	}); err != nil {
		t.Fatal(err)
	}
	online := newGroupMessage(41, "echo 在线", []string{"wxid_bot"})
	if err := env.engine.handle(context.Background(), online); err != nil {
		t.Fatal(err)
	}
	if sent := env.sender.sentRequests(); len(sent) != 1 {
		t.Fatalf("online channel sends = %d, want 1", len(sent))
	}
}

type promoteBlobStore struct {
	promoted string
}

func (s *promoteBlobStore) Put(context.Context, []byte, channel.BlobMeta) (channel.Blob, error) {
	return channel.Blob{}, errors.New("unused")
}

func (s *promoteBlobStore) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}

func (s *promoteBlobStore) Promote(_ context.Context, id string) (channel.Blob, error) {
	s.promoted = id
	return channel.Blob{ID: "blob_permanent", Size: 9, MIME: "image/png"}, nil
}

func TestIngestPromotesStagedBlobBeforeSaving(t *testing.T) {
	env := newTestEnv(t)
	blobs := &promoteBlobStore{}
	env.engine.SetBlobStore(blobs)
	incoming := Inbound{
		ChannelID: "wechat:default", ExternalID: "m-media",
		Kind: channel.MessageKindChat, MessageType: "image",
		ChatType: "group", RoomID: "room@chatroom", SenderID: "wxid_a",
		Body: "[图片]", Timestamp: time.Now(),
		Segments: []channel.Segment{
			{Type: channel.SegmentText, Text: "[图片]"},
			{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceBlob, BlobID: "blob_staged",
			}},
		},
	}
	if _, _, err := env.engine.ingest(context.Background(), incoming); err != nil {
		t.Fatal(err)
	}
	if blobs.promoted != "blob_staged" {
		t.Fatalf("promoted = %q", blobs.promoted)
	}
	messages, err := env.store.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10})
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %#v, %v", messages, err)
	}
	if !strings.Contains(messages[0].SegmentsJSON, "blob_permanent") {
		t.Fatalf("segments = %s", messages[0].SegmentsJSON)
	}
}
