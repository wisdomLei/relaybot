package protocol

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"relaybot/channel"
)

func fullCapabilities() *Capabilities {
	supported := Capability{Support: "supported"}
	return &Capabilities{
		Send: SendCapabilities{
			Text: supported, Mention: supported, Reply: supported,
			Image: supported, File: supported, Voice: supported, Video: supported,
			PassThrough: supported,
		},
		Receive: ReceiveCapabilities{
			Text: supported, Image: supported, File: supported, Voice: supported,
			Video: supported, Quote: supported, Mention: supported,
		},
		Session: SessionCapabilities{RecallOwn: supported},
		Manage: ManageCapabilities{
			Invite: supported, Remove: supported, Mute: supported, Unmute: supported,
			MuteAll: supported, UnmuteAll: supported, Announce: supported,
			SetAdmin: supported, RemoveAdmin: supported, Rename: supported,
			Leave: supported, ListMembers: supported,
		},
	}
}

func TestManifestValidate(t *testing.T) {
	valid := Manifest{
		Protocol:     Version,
		Kind:         KindAdapter,
		ID:           "wechat",
		Version:      "1.0.0",
		Channels:     []ChannelDescriptor{{ID: "wechat:default"}},
		Events:       []string{"message.created", "account.status"},
		Capabilities: fullCapabilities(),
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{"wrong protocol", func(m *Manifest) { m.Protocol = "relaybot.ext/v2" }},
		{"unknown kind", func(m *Manifest) { m.Kind = "daemon" }},
		{"bad id", func(m *Manifest) { m.ID = "WeChat" }},
		{"no version", func(m *Manifest) { m.Version = " " }},
		{"unknown event", func(m *Manifest) { m.Events = []string{"message.edited"} }},
		{"no channels", func(m *Manifest) { m.Channels = nil }},
		{"no capabilities", func(m *Manifest) { m.Capabilities = nil }},
		{"duplicate channel", func(m *Manifest) {
			m.Channels = append(m.Channels, m.Channels[0])
		}},
		{"bad settings schema", func(m *Manifest) {
			m.Settings = &SettingsContribution{Schema: json.RawMessage(`{`)}
		}},
		{"unknown support level", func(m *Manifest) {
			m.Capabilities.Send.Text = Capability{Support: "sometimes"}
		}},
		{"conditional without constraints", func(m *Manifest) {
			m.Capabilities.Send.Mention = Capability{Support: "conditional"}
		}},
		{"unsupported with constraints", func(m *Manifest) {
			m.Capabilities.Send.PassThrough = Capability{
				Support:     "unsupported",
				Constraints: &Constraints{Formats: []string{"x"}},
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			manifest := valid
			caps := *valid.Capabilities
			manifest.Capabilities = &caps
			tc.mutate(&manifest)
			if err := manifest.Validate(); err == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
		})
	}
}

func TestManifestOmitsUnsupportedCapabilities(t *testing.T) {
	// An adapter that cannot do group management should be able to say nothing
	// about it instead of spelling out twelve "unsupported" entries.
	caps := fullCapabilities()
	caps.Manage = ManageCapabilities{}
	caps.Receive.Image = Capability{}
	if err := caps.Validate(); err != nil {
		t.Fatalf("omitted capabilities rejected: %v", err)
	}
	host := caps.ToChannel()
	if host.Manage.Invite.Support != "" || host.Receive.Image.Support != "" {
		t.Fatalf("omitted capabilities should stay empty: %+v", host)
	}
}

func TestConditionalCapabilityRoundTrip(t *testing.T) {
	caps := fullCapabilities()
	caps.Send.Image = Capability{
		Support: "conditional",
		Reason:  "URL only",
		Constraints: &Constraints{
			MaxBytes:          1 << 20,
			MaxDuration:       60,
			MaxSegments:       4,
			ChatTypes:         []string{"group"},
			MediaSources:      []string{"url"},
			Formats:           []string{"png", "jpeg"},
			RequiresPublicURL: true,
		},
	}
	if err := caps.Validate(); err != nil {
		t.Fatalf("conditional capabilities rejected: %v", err)
	}
	got := caps.ToChannel().Send.Image
	if got.Support != channel.Conditional || got.Constraints == nil {
		t.Fatalf("constraints lost: %+v", got)
	}
	if got.Constraints.MaxBytes != 1<<20 || got.Constraints.MaxDuration != 60 ||
		len(got.Constraints.ChatTypes) != 1 || got.Constraints.ChatTypes[0] != channel.ChatGroup ||
		len(got.Constraints.MediaSources) != 1 || got.Constraints.MediaSources[0] != channel.MediaSourceURL ||
		!got.Constraints.RequiresPublicURL {
		t.Fatalf("constraints mismatch: %+v", got.Constraints)
	}
	back := CapabilitiesFromChannel(caps.ToChannel())
	if back.Send.Image.Constraints == nil || len(back.Send.Image.Constraints.Formats) != 2 {
		t.Fatalf("formats lost on the way back: %+v", back.Send.Image)
	}
}

func TestEventRoundTrip(t *testing.T) {
	occurred := time.Date(2026, 11, 30, 12, 0, 0, 123456789, time.UTC)
	original := channel.Event{
		ID:         "evt_1",
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageCreated,
		OccurredAt: occurred,
		Sequence:   "42",
		Conversation: channel.Conversation{
			ChannelID: "wechat:default",
			ID:        "room@chatroom",
			ChatType:  channel.ChatGroup,
			Name:      "测试群",
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_a", Name: "甲"},
		Raw:    json.RawMessage(`{"platform":"wechat"}`),
		Message: &channel.Message{
			Ref: channel.MessageRef{
				ChannelID:   "wechat:default",
				ID:          "msg_1",
				RestoreData: json.RawMessage(`{"key":"restore"}`),
			},
			Segments: []channel.Segment{
				{Type: channel.SegmentText, Text: "你好"},
				{Type: channel.SegmentImage, Media: &channel.Media{
					Source: channel.MediaSourceURL,
					URL:    "https://example.com/a.png",
					Width:  640,
					Height: 480,
				}},
			},
			Mentions:     []channel.Actor{{ChannelID: "wechat:default", ID: "wxid_bot", Name: "机器人"}},
			MentionedBot: true,
			QuotedBot:    true,
			ReplyTo: &channel.MessageRef{
				ChannelID: "wechat:default",
				ID:        "msg_0",
			},
			Passthrough: &channel.Passthrough{Format: "wechat.appmsg", Data: json.RawMessage(`{"t":1}`)},
			Native: &channel.NativeMessage{
				Key: "k", ID: "msg_1", NewID: "n", Type: "text", Raw: "<xml/>",
			},
		},
	}

	encoded, err := json.Marshal(EventToWire(original))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Event
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got, err := EventFromWire(decoded)
	if err != nil {
		t.Fatalf("from wire: %v", err)
	}

	if got.ID != original.ID || got.ChannelID != original.ChannelID || got.Type != original.Type {
		t.Fatalf("identity mismatch: %+v", got)
	}
	if !got.OccurredAt.Equal(original.OccurredAt) {
		t.Fatalf("occurredAt mismatch: %v vs %v", got.OccurredAt, original.OccurredAt)
	}
	if string(got.Raw) != string(original.Raw) {
		t.Fatalf("raw mismatch: %s vs %s", got.Raw, original.Raw)
	}
	if got.Message == nil {
		t.Fatal("message lost")
	}
	if got.Message.PlainText() != "你好" || !got.Message.MentionedBot || !got.Message.QuotedBot {
		t.Fatalf("message fields lost: %+v", got.Message)
	}
	if len(got.Message.Segments) != 2 || got.Message.Segments[1].Media == nil ||
		got.Message.Segments[1].Media.URL != "https://example.com/a.png" ||
		got.Message.Segments[1].Media.Width != 640 {
		t.Fatalf("segments lost: %+v", got.Message.Segments)
	}
	if len(got.Message.Mentions) != 1 || got.Message.Mentions[0].ID != "wxid_bot" {
		t.Fatalf("mentions lost: %+v", got.Message.Mentions)
	}
	if got.Message.ReplyTo == nil || got.Message.ReplyTo.ID != "msg_0" {
		t.Fatalf("reply lost: %+v", got.Message.ReplyTo)
	}
	if string(got.Message.Ref.RestoreData) != `{"key":"restore"}` {
		t.Fatalf("restore data lost: %s", got.Message.Ref.RestoreData)
	}
	if got.Message.Passthrough == nil || got.Message.Passthrough.Format != "wechat.appmsg" {
		t.Fatalf("passthrough lost: %+v", got.Message.Passthrough)
	}
	// Native is host-internal transitional data and never crosses the wire.
	if got.Message.Native != nil {
		t.Fatalf("native leaked onto the wire: %+v", got.Message.Native)
	}
}

func TestAccountStatusRoundTrip(t *testing.T) {
	original := channel.Event{
		ID:         "evt_2",
		ChannelID:  "wechat:default",
		Type:       channel.EventAccountStatus,
		OccurredAt: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default",
		},
		Account: &channel.AccountStatus{
			Account: channel.Account{ID: "wxid_bot", Name: "机器人", Online: false},
			State:   channel.AccountExpired,
			Reason:  "session expired",
			Since:   time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC),
		},
	}
	got, err := EventFromWire(EventToWire(original))
	if err != nil {
		t.Fatal(err)
	}
	if got.Account == nil || got.Account.State != channel.AccountExpired ||
		got.Account.Account.ID != "wxid_bot" || got.Account.Account.Online {
		t.Fatalf("account status lost: %+v", got.Account)
	}
}

func TestOutboundRoundTrip(t *testing.T) {
	original := channel.Outbound{
		Target: channel.Conversation{
			ChannelID: "wechat:default",
			ID:        "room@chatroom",
			ChatType:  channel.ChatGroup,
		},
		Segments: []channel.Segment{
			{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceURL,
				URL:    "https://example.com/a.png",
				MIME:   "image/png",
				Size:   1024,
			}},
			{Type: channel.SegmentText, Text: "接着"},
		},
		Mentions: []string{"wxid_a"},
		ReplyTo: &channel.MessageRef{
			ChannelID:   "wechat:default",
			ID:          "msg_1",
			RestoreData: json.RawMessage(`{"quote":1}`),
		},
		IdempotencyKey: "idem_1",
		RestoreData:    json.RawMessage(`{"restore":true}`),
	}

	encoded, err := json.Marshal(OutboundToWire(original))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Outbound
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got, err := OutboundFromWire(decoded)
	if err != nil {
		t.Fatalf("from wire: %v", err)
	}
	if got.Target.ID != original.Target.ID || got.IdempotencyKey != original.IdempotencyKey {
		t.Fatalf("routing fields lost: %+v", got)
	}
	if len(got.Segments) != 2 || got.Segments[0].Media == nil ||
		got.Segments[0].Media.URL != "https://example.com/a.png" ||
		got.Segments[1].Text != "接着" {
		t.Fatalf("segments lost: %+v", got.Segments)
	}
	if len(got.Mentions) != 1 || got.Mentions[0] != "wxid_a" {
		t.Fatalf("mentions lost: %+v", got.Mentions)
	}
	if got.ReplyTo == nil || string(got.ReplyTo.RestoreData) != `{"quote":1}` {
		t.Fatalf("reply restore data lost: %+v", got.ReplyTo)
	}
	if string(got.RestoreData) != `{"restore":true}` {
		t.Fatalf("outbound restore data lost: %s", got.RestoreData)
	}
}

func TestFrameRoundTrip(t *testing.T) {
	outbound := channel.Outbound{
		Target: channel.Conversation{
			ChannelID: "wechat:default",
			ID:        "wxid_a",
			ChatType:  channel.ChatPrivate,
		},
		Segments: channel.TextSegments("hi"),
	}
	frame, err := NewSendFrame("cmd_1", "wechat:default", outbound)
	if err != nil {
		t.Fatalf("new send frame: %v", err)
	}
	encoded, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded Frame
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Type != FrameSend || decoded.ID != "cmd_1" || decoded.Version != FrameVersion {
		t.Fatalf("envelope lost: %+v", decoded)
	}
	var command SendCommand
	if err := decoded.DecodePayload(&command); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if command.ChannelID != "wechat:default" || command.Outbound.Segments[0].Text != "hi" {
		t.Fatalf("payload lost: %+v", command)
	}
}

func TestErrorCodes(t *testing.T) {
	cases := []struct {
		err  error
		want Code
	}{
		{channel.ErrUnsupported, CodeUnsupported},
		{errors.Join(errors.New("ctx"), channel.ErrPermission), CodePermission},
		{channel.ErrNotFound, CodeNotFound},
		{channel.ErrExpired, CodeExpired},
		{channel.ErrRateLimited, CodeRateLimited},
		{channel.ErrUnavailable, CodeUnavailable},
		{channel.ErrOutcomeUnknown, CodeOutcomeUnknown},
		{errors.New("boom"), CodeInternal},
	}
	for _, tc := range cases {
		if got := CodeForError(tc.err); got != tc.want {
			t.Fatalf("CodeForError(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}

	wire := FromError(channel.ErrRateLimited)
	if wire == nil || wire.Code != CodeRateLimited {
		t.Fatalf("FromError = %+v", wire)
	}
	if !errors.Is(wire.AsError(), channel.ErrRateLimited) {
		t.Fatal("AsError lost the sentinel")
	}
}

func TestResultFrame(t *testing.T) {
	receipt := channel.Receipt{
		Messages: []channel.MessageRef{
			{ChannelID: "wechat:default", ID: "msg_9"},
			{ChannelID: "wechat:default", ID: "msg_10"},
		},
		SentAt:  time.Date(2026, 11, 30, 12, 0, 1, 0, time.UTC),
		Outcome: channel.OutcomeSucceeded,
	}
	frame, err := NewResultFrame("cmd_1", ResultPayload{Receipt: func() *Receipt {
		wire := ReceiptToWire(receipt)
		return &wire
	}()})
	if err != nil {
		t.Fatalf("new result: %v", err)
	}
	if !frame.Succeeded() || frame.ResultError() != nil {
		t.Fatalf("result frame not recognised: %+v", frame)
	}
	var payload ResultPayload
	if err := frame.DecodePayload(&payload); err != nil {
		t.Fatalf("decode result payload: %v", err)
	}
	if payload.Receipt == nil || len(payload.Receipt.Messages) != 2 {
		t.Fatalf("receipt messages lost: %+v", payload.Receipt)
	}

	failed := NewErrorResultFrame("cmd_2", channel.ErrUnavailable)
	if failed.Succeeded() {
		t.Fatal("failed frame reported success")
	}
	if !errors.Is(failed.ResultError(), channel.ErrUnavailable) {
		t.Fatalf("ResultError = %v", failed.ResultError())
	}
}

func TestManageFrameRoundTrip(t *testing.T) {
	request := channel.ManageRequest{
		Target: channel.Conversation{
			ChannelID: "qq:bot",
			ID:        "123456",
			ChatType:  channel.ChatGroup,
		},
		Action:   channel.ManageMute,
		Members:  []string{"10001", "10002"},
		Duration: 600,
		Reason:   "刷屏",
	}
	frame, err := NewManageFrame("cmd_1", "qq:bot", request)
	if err != nil {
		t.Fatalf("new manage frame: %v", err)
	}
	if frame.Type != FrameManage {
		t.Fatalf("frame type = %q", frame.Type)
	}
	var command ManageCommand
	if err := frame.DecodePayload(&command); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if command.ChannelID != "qq:bot" {
		t.Fatalf("channel id = %q", command.ChannelID)
	}
	got := ManageFromWire(command.Request)
	if got.Action != channel.ManageMute || got.Duration != 600 ||
		len(got.Members) != 2 || got.Members[0] != "10001" || got.Reason != "刷屏" {
		t.Fatalf("manage request lost: %+v", got)
	}

	result := channel.ManageResult{
		Affected: []string{"10001"},
		Members:  []channel.GroupMember{{ID: "10001", Name: "甲", DisplayName: "群名片"}},
	}
	wire := ManageResultToWire(result)
	back := ManageResultFromWire(wire)
	if len(back.Affected) != 1 || len(back.Members) != 1 ||
		back.Members[0].DisplayName != "群名片" {
		t.Fatalf("manage result lost: %+v", back)
	}
}

func TestManageCapabilitiesRoundTrip(t *testing.T) {
	caps := fullCapabilities()
	caps.Manage.Mute = Capability{
		Support:     "conditional",
		Constraints: &Constraints{MaxTargets: 20, RequiresPlatformRole: "owner_or_admin"},
	}
	caps.Manage.Unmute = Capability{Support: "unsupported", Reason: "no mute"}
	if err := caps.Validate(); err != nil {
		t.Fatalf("manage capabilities rejected: %v", err)
	}
	host := caps.ToChannel()
	if host.Manage.Mute.Support != channel.Conditional || host.Manage.Mute.Constraints == nil ||
		host.Manage.Mute.Constraints.MaxTargets != 20 ||
		host.Manage.Mute.Constraints.RequiresPlatformRole != "owner_or_admin" {
		t.Fatalf("manage constraints lost: %+v", host.Manage.Mute)
	}
	if host.Manage.Unmute.Support != channel.Unsupported {
		t.Fatalf("unmute capability lost: %+v", host.Manage.Unmute)
	}
}
