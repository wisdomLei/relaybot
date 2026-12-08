package extserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/extension"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/channelhub"
)

type recordingSink struct {
	mu     sync.Mutex
	events []channel.Event
	err    error
}

func (s *recordingSink) Submit(_ context.Context, event channel.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.events = append(s.events, event)
	return nil
}

func (s *recordingSink) snapshot() []channel.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]channel.Event(nil), s.events...)
}

func supported() protocol.Capability { return protocol.Capability{Support: "supported"} }

func testManifest(id string, channels ...string) protocol.Manifest {
	descriptors := make([]protocol.ChannelDescriptor, 0, len(channels))
	for _, name := range channels {
		descriptors = append(descriptors, protocol.ChannelDescriptor{ID: name})
	}
	caps := &protocol.Capabilities{
		Send: protocol.SendCapabilities{
			Text: supported(), Mention: supported(), Reply: supported(),
			Image: supported(), File: supported(), Voice: supported(), Video: supported(),
			PassThrough: supported(),
		},
		Receive: protocol.ReceiveCapabilities{
			Text: supported(), Image: supported(), File: supported(), Voice: supported(),
			Video: supported(), Quote: supported(), Mention: supported(),
		},
		Session: protocol.SessionCapabilities{RecallOwn: supported()},
		Manage: protocol.ManageCapabilities{
			Invite: supported(), Remove: supported(), Mute: supported(), Unmute: supported(),
			MuteAll: supported(), UnmuteAll: supported(), Announce: supported(),
			SetAdmin: supported(), RemoveAdmin: supported(), Rename: supported(),
			Leave: supported(), ListMembers: supported(),
		},
	}
	return protocol.Manifest{
		Protocol:     protocol.Version,
		Kind:         protocol.KindAdapter,
		ID:           id,
		Version:      "1.0.0",
		Channels:     descriptors,
		Events:       []string{"message.created", "account.status"},
		Capabilities: caps,
	}
}

type testHandler struct {
	receipt channel.Receipt
	err     error
}

func (h *testHandler) Send(_ context.Context, channelID channel.ChannelID, _ channel.Outbound) (channel.Receipt, error) {
	if h.err != nil {
		return channel.Receipt{}, h.err
	}
	receipt := h.receipt
	if len(receipt.Messages) == 0 {
		receipt.Messages = []channel.MessageRef{{ChannelID: channelID, ID: "sent_1"}}
	}
	receipt.Outcome = channel.OutcomeSucceeded
	return receipt, nil
}

func (h *testHandler) Recall(context.Context, channel.RecallRequest) error { return h.err }

func (h *testHandler) Manage(_ context.Context, request channel.ManageRequest) (channel.ManageResult, error) {
	return channel.ManageResult{Affected: request.Members}, h.err
}

func (h *testHandler) Config(context.Context, json.RawMessage) error { return h.err }

type fixture struct {
	server *Server
	http   *httptest.Server
	client *extension.Client
	sink   *recordingSink
}

func newFixture(t *testing.T, heartbeat time.Duration) *fixture {
	t.Helper()
	return newFixtureWith(t, heartbeat, nil)
}

func newFixtureWith(t *testing.T, heartbeat time.Duration, configure func(*Config)) *fixture {
	t.Helper()
	sink := &recordingSink{}
	cfg := Config{
		BootstrapToken: "bootstrap",
		Heartbeat:      heartbeat,
		Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Events:         sink,
	}
	if configure != nil {
		configure(&cfg)
	}
	server, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		_ = server.Close()
	})
	client, err := extension.New(extension.Config{
		BaseURL:        httpServer.URL,
		BootstrapToken: "bootstrap",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{server: server, http: httpServer, client: client, sink: sink}
}

func (f *fixture) register(t *testing.T, manifest protocol.Manifest) *extension.Session {
	t.Helper()
	session, err := f.client.Register(context.Background(), manifest)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func (f *fixture) run(t *testing.T, session *extension.Session, handler extension.Handler) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- session.Run(ctx, handler) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("extension run did not stop")
		}
	})
	return cancel
}

func TestRegisterAndSend(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	f.run(t, session, &testHandler{})

	sender, ok := f.server.SenderFor("wechat:default")
	if !ok {
		t.Fatal("channel was not registered")
	}
	if sender.Capabilities().Send.Text.Support != channel.Supported {
		t.Fatalf("capabilities = %#v", sender.Capabilities())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	receipt, err := sender.Send(ctx, channel.TextOutbound(channel.Conversation{
		ChannelID: "wechat:default", ID: "wxid_a", ChatType: channel.ChatPrivate,
	}, "hi"))
	if err != nil {
		t.Fatal(err)
	}
	if primary, ok := receipt.Primary(); !ok || primary.ID != "sent_1" {
		t.Fatalf("receipt = %#v", receipt)
	}
}

func TestRecallAndManage(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("qq", "qq:bot"))
	f.run(t, session, &testHandler{})
	sender, _ := f.server.SenderFor("qq:bot")

	recaller, ok := sender.(channelhub.Recaller)
	if !ok {
		t.Fatal("sender does not implement recall")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := recaller.Recall(ctx, channel.RecallRequest{
		Target:  channel.Conversation{ChannelID: "qq:bot", ID: "123", ChatType: channel.ChatGroup},
		Message: channel.MessageRef{ChannelID: "qq:bot", ID: "1"},
	}); err != nil {
		t.Fatal(err)
	}

	manager, ok := sender.(channel.Manager)
	if !ok {
		t.Fatal("sender does not implement manage")
	}
	result, err := manager.Manage(ctx, channel.ManageRequest{
		Target:   channel.Conversation{ChannelID: "qq:bot", ID: "123", ChatType: channel.ChatGroup},
		Action:   channel.ManageMute,
		Members:  []string{"10001"},
		Duration: 60,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Affected) != 1 || result.Affected[0] != "10001" {
		t.Fatalf("manage result = %#v", result)
	}
}

func TestUnsupportedCommandReturnsSentinel(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("reader", "reader:default"))
	f.run(t, session, struct{}{}) // handler implements nothing
	sender, _ := f.server.SenderFor("reader:default")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := sender.Send(ctx, channel.TextOutbound(channel.Conversation{
		ChannelID: "reader:default", ID: "wxid_a", ChatType: channel.ChatPrivate,
	}, "hi"))
	if !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
}

func TestEventsAreDeliveredAndDeduplicated(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	event := channel.Event{
		ID:         "evt_1",
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageCreated,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender:  channel.Actor{ChannelID: "wechat:default", ID: "wxid_a"},
		Message: &channel.Message{Ref: channel.MessageRef{ChannelID: "wechat:default", ID: "m1"}},
	}
	if err := session.SubmitEvents(context.Background(), []channel.Event{event}); err != nil {
		t.Fatal(err)
	}
	if err := session.SubmitEvents(context.Background(), []channel.Event{event}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.sink.snapshot()); got != 1 {
		t.Fatalf("delivered %d events, want 1", got)
	}

	undeclared := event
	undeclared.ID = "evt_2"
	undeclared.Type = channel.EventMessageRecalled
	if err := session.SubmitEvents(context.Background(), []channel.Event{undeclared}); err == nil {
		t.Fatal("undeclared event type was accepted")
	}
	wrongChannel := event
	wrongChannel.ID = "evt_3"
	wrongChannel.ChannelID = "qq:bot"
	if err := session.SubmitEvents(context.Background(), []channel.Event{wrongChannel}); err == nil {
		t.Fatal("event for an unregistered channel was accepted")
	}
}

// A full ingest queue is reported as 429 with Retry-After, the retry signal
// the protocol promises, and the dedupe claim is released so a resubmission of
// the same event is accepted once the host has room again.
func TestEventBackpressureReturns429AndReleasesDedupe(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	event := channel.Event{
		ID:         "evt_pressure",
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageCreated,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender:  channel.Actor{ChannelID: "wechat:default", ID: "wxid_a"},
		Message: &channel.Message{Ref: channel.MessageRef{ChannelID: "wechat:default", ID: "m1"}},
	}

	f.sink.mu.Lock()
	f.sink.err = channel.ErrBackpressure
	f.sink.mu.Unlock()
	err := session.SubmitEvents(context.Background(), []channel.Event{event})
	if err == nil || !strings.Contains(err.Error(), "429") {
		t.Fatalf("backpressure error = %v, want HTTP 429", err)
	}

	f.sink.mu.Lock()
	f.sink.err = nil
	f.sink.mu.Unlock()
	if err := session.SubmitEvents(context.Background(), []channel.Event{event}); err != nil {
		t.Fatalf("resubmission after backpressure: %v", err)
	}
	if got := len(f.sink.snapshot()); got != 1 {
		t.Fatalf("delivered %d events after retry, want 1", got)
	}
}

func TestAdapterMaySubmitDeclaredRecallEvent(t *testing.T) {
	f := newFixture(t, time.Second)
	manifest := testManifest("wechat", "wechat:default")
	manifest.Events = append(manifest.Events, string(channel.EventMessageRecalled))
	session := f.register(t, manifest)
	event := channel.Event{
		ID:         "recall_1",
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageRecalled,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_operator"},
		Recall: &channel.RecallNotice{
			Message: channel.MessageRef{ChannelID: "wechat:default", ID: "m1"},
		},
	}
	if err := session.SubmitEvents(context.Background(), []channel.Event{event}); err != nil {
		t.Fatal(err)
	}
	events := f.sink.snapshot()
	if len(events) != 1 || events[0].Type != channel.EventMessageRecalled ||
		events[0].Recall == nil || events[0].Recall.Message.ID != "m1" {
		t.Fatalf("recall events = %+v", events)
	}
}

func TestBlobUploadDownload(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	blobID, err := session.UploadBlob(context.Background(), "image/png", []byte("png-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	data, mediaType, err := session.DownloadBlob(context.Background(), blobID)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "png-bytes" || mediaType != "image/png" {
		t.Fatalf("blob = %q, %q", data, mediaType)
	}
}

func TestRegisterRejectsBadTokensAndRemote(t *testing.T) {
	f := newFixture(t, time.Second)
	body, _ := json.Marshal(testManifest("wechat", "wechat:default"))
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/v1/register", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer wrong")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", response.StatusCode)
	}

	session := f.register(t, testManifest("wechat", "wechat:default"))
	request, _ = http.NewRequest(http.MethodPost, f.http.URL+"/v1/sessions/"+session.ID+"/heartbeat", nil)
	request.Header.Set("Authorization", "Bearer wrong")
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("heartbeat status = %d", response.StatusCode)
	}
}

func TestReregistrationReplacesOldSession(t *testing.T) {
	f := newFixture(t, time.Second)
	first := f.register(t, testManifest("wechat", "wechat:default"))
	oldSender, _ := f.server.SenderFor("wechat:default")
	f.run(t, first, &testHandler{})

	second := f.register(t, testManifest("wechat", "wechat:default"))
	f.run(t, second, &testHandler{})
	newSender, _ := f.server.SenderFor("wechat:default")
	if newSender == oldSender {
		t.Fatal("re-registration kept the old sender")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := oldSender.Send(ctx, channel.TextOutbound(channel.Conversation{
		ChannelID: "wechat:default", ID: "wxid_a", ChatType: channel.ChatPrivate,
	}, "hi"))
	if !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("old session error = %v", err)
	}
}

func TestSessionTimesOutWithoutHeartbeat(t *testing.T) {
	f := newFixture(t, 40*time.Millisecond)
	f.register(t, testManifest("wechat", "wechat:default"))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := f.server.SenderFor("wechat:default"); !ok {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("idle session was not reclaimed")
}

func TestEventSinkFailureReleasesDedupe(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	event := channel.Event{
		ID: "evt_1", ChannelID: "wechat:default", Type: channel.EventMessageCreated,
		OccurredAt:   time.Now(),
		Conversation: channel.Conversation{ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup},
		Sender:       channel.Actor{ChannelID: "wechat:default", ID: "wxid_a"},
		Message:      &channel.Message{Ref: channel.MessageRef{ChannelID: "wechat:default", ID: "m1"}},
	}
	f.sink.err = errors.New("full")
	if err := session.SubmitEvents(context.Background(), []channel.Event{event}); err == nil {
		t.Fatal("sink failure was reported as success")
	}
	f.sink.err = nil
	if err := session.SubmitEvents(context.Background(), []channel.Event{event}); err != nil {
		t.Fatalf("retry after failure was rejected as duplicate: %v", err)
	}
	if got := len(f.sink.snapshot()); got != 1 {
		t.Fatalf("delivered %d events, want 1", got)
	}
}

func TestChannelsFollowHubRegistration(t *testing.T) {
	hub, err := channelhub.New()
	if err != nil {
		t.Fatal(err)
	}
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.OnChannel = func(sender channelhub.Sender, _ channel.Account) { _ = hub.Register(sender) }
		cfg.OnChannelRemoved = hub.Unregister
	})
	f.register(t, testManifest("wechat", "wechat:default"))
	first, ok := hub.Lookup("wechat:default")
	if !ok {
		t.Fatal("channel was not registered in the hub")
	}

	f.register(t, testManifest("wechat", "wechat:default"))
	second, ok := hub.Lookup("wechat:default")
	if !ok || second == first {
		t.Fatalf("replacement did not reach the hub: %#v, %v", second, ok)
	}

	// The old session closes after the replacement is installed. Its delayed
	// removal must not take the new channel down.
	hub.Unregister(first)
	if current, ok := hub.Lookup("wechat:default"); !ok || current != second {
		t.Fatal("stale session removed the replacement channel")
	}

	if err := f.server.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok := hub.Lookup("wechat:default"); ok {
		t.Fatal("closing the host left a channel registered")
	}
}

func TestAccountStatusEventIsDelivered(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	status := channel.AccountStatus{
		Account: channel.Account{ID: "wxid_bot", Name: "机器人", Online: true},
		State:   channel.AccountOnline,
		Since:   time.Now(),
	}
	if err := session.SubmitEvents(context.Background(), []channel.Event{{
		ID:         "evt_status",
		ChannelID:  "wechat:default",
		Type:       channel.EventAccountStatus,
		OccurredAt: time.Now(),
		Account:    &status,
	}}); err != nil {
		t.Fatal(err)
	}
	events := f.sink.snapshot()
	if len(events) != 1 || events[0].Type != channel.EventAccountStatus ||
		events[0].Account == nil || events[0].Account.State != channel.AccountOnline {
		t.Fatalf("events = %#v", events)
	}
}
