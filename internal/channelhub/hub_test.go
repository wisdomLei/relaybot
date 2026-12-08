package channelhub

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

type fakeSender struct {
	id        channel.ChannelID
	caps      channel.Capabilities
	received  *[]channel.Outbound
	recalled  *[]channel.RecallRequest
	managed   *[]channel.ManageRequest
	recallErr error
	receipt   channel.Receipt
	err       error
}

func (f fakeSender) ID() channel.ChannelID { return f.id }
func (f fakeSender) Capabilities() channel.Capabilities {
	return f.caps
}
func (f fakeSender) Send(ctx context.Context, request channel.Outbound) (channel.Receipt, error) {
	if f.received != nil {
		*f.received = append(*f.received, request)
	}
	return f.receipt, f.err
}

func (f fakeSender) Recall(ctx context.Context, request channel.RecallRequest) error {
	if f.recalled != nil {
		*f.recalled = append(*f.recalled, request)
	}
	return f.recallErr
}

func (f fakeSender) Manage(_ context.Context, request channel.ManageRequest) (channel.ManageResult, error) {
	if f.managed != nil {
		*f.managed = append(*f.managed, request)
	}
	return channel.ManageResult{Affected: request.Members}, nil
}

func supportedCaps() channel.Capabilities {
	ok := channel.Capability{Support: channel.Supported}
	return channel.Capabilities{
		Send:    channel.SendCapabilities{Text: ok, Mention: ok, Reply: ok},
		Session: channel.SessionCapabilities{RecallOwn: ok},
	}
}

func mediaCaps() channel.Capabilities {
	caps := supportedCaps()
	caps.Send.Image = channel.Capability{Support: channel.Supported}
	caps.Send.Video = channel.Capability{Support: channel.Supported}
	return caps
}

func manageCaps() channel.Capabilities {
	caps := supportedCaps()
	ok := channel.Capability{Support: channel.Supported}
	caps.Manage = channel.ManageCapabilities{
		Invite: ok, Remove: ok, Announce: ok, SetAdmin: ok,
		RemoveAdmin: ok, Rename: ok, Leave: ok, ListMembers: ok,
	}
	return caps
}

func textOutbound(id channel.ChannelID, chatType channel.ChatType, text string) channel.Outbound {
	return channel.TextOutbound(channel.Conversation{ChannelID: id, ID: "peer", ChatType: chatType}, text)
}

func TestNewRejectsDuplicateAndEmptyChannels(t *testing.T) {
	caps := supportedCaps()
	if _, err := New(fakeSender{id: ""}, fakeSender{id: "a", caps: caps}); err == nil {
		t.Fatal("empty channel id was accepted")
	}
	if _, err := New(fakeSender{id: "a", caps: caps}, fakeSender{id: "a", caps: caps}); err == nil {
		t.Fatal("duplicate channel id was accepted")
	}
}

func TestSendValidatesBeforeCallingAdapter(t *testing.T) {
	var received []channel.Outbound
	sender := fakeSender{id: "wechat:default", caps: supportedCaps(), received: &received}
	hub, err := New(sender)
	if err != nil {
		t.Fatal(err)
	}
	request := textOutbound(sender.id, channel.ChatPrivate, "hi")
	if _, err := hub.Send(context.Background(), sender.id, request); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 || received[0].Segments[0].Text != "hi" {
		t.Fatalf("adapter requests = %#v", received)
	}
}

func TestSendRejectsCrossChannelAndUnsupportedCapabilities(t *testing.T) {
	request := textOutbound("qq:bot", channel.ChatGroup, "hi")
	hub, err := New(fakeSender{id: "wechat:default", caps: supportedCaps()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Send(context.Background(), "wechat:default", request); err == nil {
		t.Fatal("cross-channel request was accepted")
	}
	if _, err := hub.Send(context.Background(), "missing", request); !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("missing channel error = %v", err)
	}

	unsupported := supportedCaps()
	unsupported.Send.Text = channel.Capability{Support: channel.Unsupported}
	hub, err = New(fakeSender{id: "wechat:default", caps: unsupported})
	if err != nil {
		t.Fatal(err)
	}
	request.Target.ChannelID = "wechat:default"
	if _, err := hub.Send(context.Background(), "wechat:default", request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("unsupported text error = %v", err)
	}
}

func TestSendMentionAndReplyRules(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	hub, _ := New(fakeSender{id: id, caps: supportedCaps()})
	private := textOutbound(id, channel.ChatPrivate, "hi")
	private.Mentions = []string{"wxid_a"}
	if _, err := hub.Send(context.Background(), id, private); err == nil {
		t.Fatal("private mention was accepted")
	}

	replyAndMention := textOutbound(id, channel.ChatGroup, "hi")
	replyAndMention.Mentions = []string{"wxid_a"}
	replyAndMention.ReplyTo = &channel.MessageRef{ChannelID: id, ID: "8"}
	if _, err := hub.Send(context.Background(), id, replyAndMention); err == nil {
		t.Fatal("mention with reply was accepted")
	}

	// Mentions are allowed with mixed segments as long as a text segment exists.
	mixed := channel.Outbound{
		Target: channel.Conversation{ChannelID: id, ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments: []channel.Segment{
			{Type: channel.SegmentImage, Media: &channel.Media{Source: channel.MediaSourceURL, URL: "https://example.com/a.png"}},
			{Type: channel.SegmentText, Text: "看图"},
		},
		Mentions: []string{"wxid_a"},
	}
	hubMixed, _ := New(fakeSender{id: id, caps: mediaCaps()})
	if _, err := hubMixed.Send(context.Background(), id, mixed); err != nil {
		t.Fatalf("mixed mention rejected: %v", err)
	}
}

func TestSendNormalizesReceiptAndRejectsForeignReceipt(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	sender := fakeSender{
		id:   id,
		caps: supportedCaps(),
		receipt: channel.Receipt{
			Messages: []channel.MessageRef{{ChannelID: id, ID: "8"}},
			SentAt:   time.Unix(1700000000, 0),
		},
	}
	hub, _ := New(sender)
	request := textOutbound(id, channel.ChatPrivate, "hi")
	receipt, err := hub.Send(context.Background(), id, request)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Outcome != channel.OutcomeSucceeded {
		t.Fatalf("outcome = %q", receipt.Outcome)
	}

	sender.receipt.Messages[0].ChannelID = "qq:bot"
	hub, _ = New(sender)
	if _, err := hub.Send(context.Background(), id, request); err == nil {
		t.Fatal("foreign receipt was accepted")
	}
}

func TestSendPreservesOutcomeUnknown(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	hub, _ := New(fakeSender{
		id: id, caps: supportedCaps(),
		receipt: channel.Receipt{Outcome: channel.OutcomeUnknown},
		err:     channel.ErrOutcomeUnknown,
	})
	_, err := hub.Send(context.Background(), id, textOutbound(id, channel.ChatPrivate, "hi"))
	if !errors.Is(err, channel.ErrOutcomeUnknown) {
		t.Fatalf("error = %v", err)
	}
}

func TestSendValidatesMediaSegments(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	var received []channel.Outbound
	sender := fakeSender{id: id, caps: mediaCaps(), received: &received}
	hub, _ := New(sender)
	request := channel.Outbound{
		Target: channel.Conversation{ChannelID: id, ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments: []channel.Segment{{
			Type:  channel.SegmentImage,
			Media: &channel.Media{Source: channel.MediaSourceURL, URL: "https://example.com/a.png"},
		}},
	}
	if _, err := hub.Send(context.Background(), id, request); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 || len(received[0].Segments) != 1 {
		t.Fatalf("requests = %#v", received)
	}

	media := request.Segments[0].Media
	media.URL = "file:///etc/passwd"
	if _, err := hub.Send(context.Background(), id, request); err == nil {
		t.Fatal("non-HTTP media URL was accepted")
	}
	media.URL = "https://bot@example.com/a.png"
	if _, err := hub.Send(context.Background(), id, request); err == nil {
		t.Fatal("credentialed media URL was accepted")
	}
	media.URL = "http://127.0.0.1/a.png"
	if _, err := hub.Send(context.Background(), id, request); err == nil {
		t.Fatal("loopback media URL was accepted")
	}
	media.URL = "https://example.com/a.mp4"
	request.Segments[0].Type = channel.SegmentVideo
	if _, err := hub.Send(context.Background(), id, request); err != nil {
		t.Fatalf("supported video rejected: %v", err)
	}
	request.Segments[0].Type = channel.SegmentVoice
	if _, err := hub.Send(context.Background(), id, request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("unsupported voice error = %v", err)
	}
}

func TestSendAppliesConstraints(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	caps := supportedCaps()
	caps.Send.Mention = channel.Capability{
		Support:     channel.Conditional,
		Constraints: &channel.Constraints{ChatTypes: []channel.ChatType{channel.ChatGroup}},
	}
	caps.Send.Image = channel.Capability{
		Support: channel.Conditional,
		Constraints: &channel.Constraints{
			MaxBytes:     1024,
			MediaSources: []channel.MediaSource{channel.MediaSourceURL},
		},
	}
	hub, _ := New(fakeSender{id: id, caps: caps})

	tooLarge := channel.Outbound{
		Target: channel.Conversation{ChannelID: id, ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments: []channel.Segment{{
			Type:  channel.SegmentImage,
			Media: &channel.Media{Source: channel.MediaSourceURL, URL: "https://example.com/a.png", Size: 2048},
		}},
	}
	if _, err := hub.Send(context.Background(), id, tooLarge); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("oversized media error = %v", err)
	}

	blob := tooLarge
	blob.Segments = []channel.Segment{{
		Type:  channel.SegmentImage,
		Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: "blob_1", Size: 100},
	}}
	if _, err := hub.Send(context.Background(), id, blob); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("disallowed media source error = %v", err)
	}
}

func TestSendPassthrough(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	caps := supportedCaps()
	caps.Send.PassThrough = channel.Capability{
		Support:     channel.Conditional,
		Constraints: &channel.Constraints{Formats: []string{"wechat.appmsg"}},
	}
	hub, _ := New(fakeSender{id: id, caps: caps})
	request := channel.Outbound{
		Target:      channel.Conversation{ChannelID: id, ID: "room@chatroom", ChatType: channel.ChatGroup},
		Passthrough: &channel.Passthrough{Format: "wechat.appmsg", Data: json.RawMessage(`{"title":"x"}`)},
	}
	if _, err := hub.Send(context.Background(), id, request); err != nil {
		t.Fatal(err)
	}

	request.Passthrough.Format = "unknown.format"
	if _, err := hub.Send(context.Background(), id, request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("undeclared format error = %v", err)
	}
	request.Passthrough.Format = "wechat.appmsg"
	request.Segments = channel.TextSegments("mixed")
	if _, err := hub.Send(context.Background(), id, request); err == nil {
		t.Fatal("passthrough with segments was accepted")
	}
}

func TestManageValidatesAndDispatches(t *testing.T) {
	id := channel.ChannelID("qq:bot")
	var managed []channel.ManageRequest
	hub, _ := New(fakeSender{id: id, caps: manageCaps(), managed: &managed})
	invite := channel.ManageRequest{
		Target:  channel.Conversation{ChannelID: id, ID: "123456", ChatType: channel.ChatGroup},
		Action:  channel.ManageInvite,
		Members: []string{"10001"},
	}
	result, err := hub.Manage(context.Background(), id, invite)
	if err != nil {
		t.Fatal(err)
	}
	if len(managed) != 1 || len(result.Affected) != 1 || result.Affected[0] != "10001" {
		t.Fatalf("manage dispatch = %#v, %#v", managed, result)
	}

	announce := invite
	announce.Action = channel.ManageAnnounce
	announce.Members = nil
	announce.Text = "  "
	if _, err := hub.Manage(context.Background(), id, announce); err == nil {
		t.Fatal("announcement without text was accepted")
	}
	noMembers := invite
	noMembers.Members = nil
	if _, err := hub.Manage(context.Background(), id, noMembers); err == nil {
		t.Fatal("invite without members was accepted")
	}
	private := invite
	private.Target.ChatType = channel.ChatPrivate
	if _, err := hub.Manage(context.Background(), id, private); err == nil {
		t.Fatal("private-chat management was accepted")
	}
}

func TestManageRejectsUnsupportedAndUndeclaredActions(t *testing.T) {
	id := channel.ChannelID("qq:bot")
	request := channel.ManageRequest{
		Target:  channel.Conversation{ChannelID: id, ID: "123456", ChatType: channel.ChatGroup},
		Action:  channel.ManageMute,
		Members: []string{"10001"},
	}
	hub, _ := New(fakeSender{id: id, caps: manageCaps()})
	if _, err := hub.Manage(context.Background(), id, request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("undeclared mute error = %v", err)
	}

	caps := manageCaps()
	caps.Manage.Invite = channel.Capability{
		Support: channel.Conditional,
		Constraints: &channel.Constraints{
			ChatTypes:  []channel.ChatType{channel.ChatGroup},
			MaxTargets: 1,
		},
	}
	hub, _ = New(fakeSender{id: id, caps: caps})
	request.Action = channel.ManageInvite
	request.Members = []string{"10001", "10002"}
	if _, err := hub.Manage(context.Background(), id, request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("maxTargets error = %v", err)
	}
	request.Members = []string{"10001"}
	if _, err := hub.Manage(context.Background(), id, request); err != nil {
		t.Fatalf("single target rejected: %v", err)
	}

	request.Action = channel.ManageAction("promote")
	if _, err := hub.Manage(context.Background(), id, request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("unknown action error = %v", err)
	}
}

func TestRecallChecksChannelAndCapability(t *testing.T) {
	id := channel.ChannelID("wechat:default")
	request := channel.RecallRequest{
		Target:  channel.Conversation{ChannelID: id, ID: "room@chatroom", ChatType: channel.ChatGroup},
		Message: channel.MessageRef{ChannelID: id, ID: "8"},
	}
	var recalled []channel.RecallRequest
	hub, _ := New(fakeSender{id: id, caps: supportedCaps(), recalled: &recalled})
	if err := hub.Recall(context.Background(), id, request); err != nil {
		t.Fatal(err)
	}
	if len(recalled) != 1 {
		t.Fatalf("recalls = %#v", recalled)
	}

	request.Message.ChannelID = "qq:bot"
	if err := hub.Recall(context.Background(), id, request); err == nil {
		t.Fatal("cross-channel recall was accepted")
	}
	request.Message.ChannelID = id
	unsupported := supportedCaps()
	unsupported.Session.RecallOwn = channel.Capability{Support: channel.Unsupported}
	hub, _ = New(fakeSender{id: id, caps: unsupported})
	if err := hub.Recall(context.Background(), id, request); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("unsupported recall error = %v", err)
	}
}

func TestRegisterReplacesChannelAndStaleUnregisterKeepsNewSender(t *testing.T) {
	caps := supportedCaps()
	oldSender := &fakeSender{id: "a", caps: caps}
	newSender := &fakeSender{id: "a", caps: caps}
	hub, err := New(oldSender)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Register(newSender); err != nil {
		t.Fatal(err)
	}
	hub.Unregister(oldSender)
	if sender, ok := hub.Lookup("a"); !ok || sender != newSender {
		t.Fatalf("stale unregister removed the live sender: %#v, %v", sender, ok)
	}
	hub.Unregister(newSender)
	if _, ok := hub.Lookup("a"); ok {
		t.Fatal("unregister did not remove the sender")
	}
	if ids := hub.IDs(); len(ids) != 0 {
		t.Fatalf("ids = %v", ids)
	}
}

func TestRegisterConcurrentWithSend(t *testing.T) {
	hub, err := New()
	if err != nil {
		t.Fatal(err)
	}
	caps := supportedCaps()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			sender := &fakeSender{id: "a", caps: caps}
			if err := hub.Register(sender); err != nil {
				t.Error(err)
				return
			}
			hub.Unregister(sender)
		}
	}()
	for i := 0; i < 100; i++ {
		_, _ = hub.Send(context.Background(), "a", textOutbound("a", channel.ChatPrivate, "hi"))
		_ = hub.IDs()
	}
	<-done
}
