package wechat

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"relaybot/adapters/wechat/core"
	"relaybot/channel"
)

type fakeLogin struct {
	status core.LoginStatus
	err    error
}

func (f fakeLogin) LoginStatus(context.Context) (core.LoginStatus, error) {
	return f.status, f.err
}

func testAdapter(t *testing.T, handler http.HandlerFunc) (*Adapter, *[]map[string]any, *[]string) {
	t.Helper()
	var bodies []map[string]any
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		paths = append(paths, request.URL.Path)
		var body map[string]any
		if strings.HasPrefix(request.Header.Get("Content-Type"), "multipart/form-data") {
			if err := request.ParseMultipartForm(1 << 20); err == nil {
				body = make(map[string]any, len(request.MultipartForm.Value))
				for key, values := range request.MultipartForm.Value {
					if len(values) > 0 {
						body[key] = values[0]
					}
				}
			}
		} else {
			_ = json.NewDecoder(request.Body).Decode(&body)
		}
		bodies = append(bodies, body)
		handler(writer, request)
	}))
	t.Cleanup(server.Close)
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	return New(client, fakeLogin{}), &bodies, &paths
}

func testReceipt(writer http.ResponseWriter) {
	writer.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(writer, `{"code":0,"data":{"list":[{"id":7,"new_id":8,"client_id":"9","create_time":1700000000}]}}`)
}

func TestAdapterSendText(t *testing.T) {
	adapter, bodies, paths := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	receipt, err := adapter.Send(context.Background(), channel.Outbound{
		Target:   channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments: channel.TextSegments("你好"),
		Mentions: []string{"wxid_a", "wxid_b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*paths) != 1 || (*paths)[0] != "/api/message/text" {
		t.Fatalf("paths = %#v", *paths)
	}
	body := (*bodies)[0]
	if body["content"] != "你好" || body["receiver"] != "room@chatroom" || body["remind"] != "wxid_a,wxid_b" {
		t.Fatalf("body = %#v", body)
	}
	primary, ok := receipt.Primary()
	if !ok || primary.ChannelID != adapter.ID() || primary.ID != "8" {
		t.Fatalf("receipt = %#v", receipt)
	}
	if receipt.Outcome != channel.OutcomeSucceeded || receipt.SentAt.IsZero() {
		t.Fatalf("receipt = %#v", receipt)
	}
	native, ok := adapter.LegacyReceipt(receipt)
	if !ok || native.ID != 7 || native.NewID != 8 || native.ClientID != "9" {
		t.Fatalf("native receipt = %#v, %v", native, ok)
	}
}

func TestAdapterSendQuote(t *testing.T) {
	adapter, bodies, paths := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	reference := adapter.ReplyReference(channel.Message{
		Ref: channel.MessageRef{ID: "123"},
		Quote: &channel.Quote{
			Sender: channel.Actor{ChannelID: adapter.ID(), ID: "wxid_a"},
			Text:   "原文",
		},
	})
	if reference == nil || reference.ReplyTo == nil || reference.ReplyTo.ID != "123" {
		t.Fatalf("reference = %#v", reference)
	}
	receipt, err := adapter.Send(context.Background(), channel.Outbound{
		Target:      channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments:    channel.TextSegments("回复"),
		ReplyTo:     reference.ReplyTo,
		RestoreData: reference.RestoreData,
	})
	if err != nil {
		t.Fatal(err)
	}
	if (*paths)[0] != "/api/message/quote" {
		t.Fatalf("paths = %#v", *paths)
	}
	if body := (*bodies)[0]; body["refer_id"] != float64(123) || body["content"] != "回复" {
		t.Fatalf("body = %#v", body)
	}
	if primary, ok := receipt.Primary(); !ok || primary.ID != "8" {
		t.Fatalf("receipt = %#v", receipt)
	}
}

func TestAdapterRejectsOrphanRestoreData(t *testing.T) {
	adapter, bodies, _ := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	_, err := adapter.Send(context.Background(), channel.Outbound{
		Target:      channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom"},
		Segments:    channel.TextSegments("回复"),
		RestoreData: json.RawMessage(`{"type":1}`),
	})
	if err == nil || !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("orphan restore data error = %v", err)
	}
	if len(*bodies) != 0 {
		t.Fatalf("orphan restore data reached Core: %#v", *bodies)
	}
}

func TestAdapterSendsMedia(t *testing.T) {
	cases := []struct {
		name     string
		segment  channel.Segment
		path     string
		required map[string]string
	}{
		{
			name: "image", path: "/api/message/image",
			segment: channel.Segment{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceURL, URL: "https://example.com/a.png",
			}},
			required: map[string]string{"receiver": "room@chatroom", "image_url": "https://example.com/a.png"},
		},
		{
			name: "file", path: "/api/message/file",
			segment: channel.Segment{Type: channel.SegmentFile, Media: &channel.Media{
				Source: channel.MediaSourceURL, URL: "https://example.com/report.pdf", Name: "report.pdf",
			}},
			required: map[string]string{"receiver": "room@chatroom", "url": "https://example.com/report.pdf", "name": "report.pdf"},
		},
		{
			name: "voice", path: "/api/message/voice",
			segment: channel.Segment{Type: channel.SegmentVoice, Media: &channel.Media{
				Source: channel.MediaSourceURL, URL: "https://example.com/a.silk", Duration: 120, Format: "silk",
			}},
			required: map[string]string{"receiver": "room@chatroom", "voice_url": "https://example.com/a.silk", "duration": "120", "format": "silk"},
		},
		{
			name: "video", path: "/api/message/video",
			segment: channel.Segment{Type: channel.SegmentVideo, Media: &channel.Media{
				Source: channel.MediaSourceURL, URL: "https://example.com/a.mp4", Duration: 12,
				Thumbnail: &channel.Media{Source: channel.MediaSourceURL, URL: "https://example.com/a.jpg"},
			}},
			required: map[string]string{"receiver": "room@chatroom", "video_url": "https://example.com/a.mp4", "thumb_url": "https://example.com/a.jpg", "duration": "12"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, bodies, paths := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
				testReceipt(writer)
			})
			receipt, err := adapter.Send(context.Background(), channel.Outbound{
				Target:   channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom", ChatType: channel.ChatGroup},
				Segments: []channel.Segment{tc.segment},
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(*paths) != 1 || (*paths)[0] != tc.path {
				t.Fatalf("paths = %#v", *paths)
			}
			for key, want := range tc.required {
				if got := (*bodies)[0][key]; got != want {
					t.Fatalf("%s = %#v, want %q (body %#v)", key, got, want, (*bodies)[0])
				}
			}
			primary, ok := receipt.Primary()
			if !ok || primary.ID != "8" || receipt.Outcome != channel.OutcomeSucceeded {
				t.Fatalf("receipt = %#v", receipt)
			}
		})
	}
}

func TestAdapterSendsMixedSegments(t *testing.T) {
	adapter, bodies, paths := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	receipt, err := adapter.Send(context.Background(), channel.Outbound{
		Target: channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments: []channel.Segment{
			{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceURL, URL: "https://example.com/a.png",
			}},
			{Type: channel.SegmentText, Text: "看图"},
		},
		Mentions: []string{"wxid_a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*paths) != 2 || (*paths)[0] != "/api/message/image" || (*paths)[1] != "/api/message/text" {
		t.Fatalf("paths = %#v", *paths)
	}
	// The mention rides on the first text segment, not on the image.
	if body := (*bodies)[1]; body["content"] != "看图" || body["remind"] != "wxid_a" {
		t.Fatalf("text body = %#v", body)
	}
	if len(receipt.Messages) != 2 {
		t.Fatalf("receipt = %#v", receipt)
	}
}

type capturedRequest struct {
	method string
	path   string
	body   map[string]any
}

func testManageAdapter(t *testing.T, handler http.HandlerFunc) (*Adapter, *[]capturedRequest) {
	t.Helper()
	var captured []capturedRequest
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(request.Body).Decode(&body)
		captured = append(captured, capturedRequest{
			method: request.Method, path: request.URL.Path, body: body,
		})
		handler(writer, request)
	}))
	t.Cleanup(server.Close)
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	return New(client, fakeLogin{}), &captured
}

func manageGroup(id channel.ChannelID) channel.Conversation {
	return channel.Conversation{ChannelID: id, ID: "room@chatroom", ChatType: channel.ChatGroup}
}

func TestAdapterManageOperations(t *testing.T) {
	cases := []struct {
		name    string
		action  channel.ManageAction
		members []string
		text    string
		method  string
		path    string
		key     string
		want    any
	}{
		{
			name: "invite", action: channel.ManageInvite, members: []string{"wxid_a"},
			method: http.MethodPost, path: "/api/chatroom/members/room@chatroom",
			key: "members", want: []any{"wxid_a"},
		},
		{
			name: "remove", action: channel.ManageRemove, members: []string{"wxid_a"},
			method: http.MethodDelete, path: "/api/chatroom/members",
			key: "usernames", want: []any{"wxid_a"},
		},
		{
			name: "announce", action: channel.ManageAnnounce, text: "新公告",
			method: http.MethodPut, path: "/api/chatroom/announcement/room@chatroom",
			key: "content", want: "新公告",
		},
		{
			name: "set admin", action: channel.ManageSetAdmin, members: []string{"wxid_a"},
			method: http.MethodPost, path: "/api/chatroom/admins",
			key: "usernames", want: []any{"wxid_a"},
		},
		{
			name: "remove admin", action: channel.ManageRemoveAdmin, members: []string{"wxid_a"},
			method: http.MethodDelete, path: "/api/chatroom/admins",
			key: "usernames", want: []any{"wxid_a"},
		},
		{
			name: "rename", action: channel.ManageRename, text: "新群名",
			method: http.MethodPut, path: "/api/chatroom/name",
			key: "name", want: "新群名",
		},
		{
			name: "leave", action: channel.ManageLeave,
			method: http.MethodDelete, path: "/api/chatroom/quit/room@chatroom",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			adapter, captured := testManageAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
				testReceipt(writer)
			})
			result, err := adapter.Manage(context.Background(), channel.ManageRequest{
				Target: manageGroup(adapter.ID()), Action: tc.action,
				Members: tc.members, Text: tc.text,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(*captured) != 1 {
				t.Fatalf("requests = %#v", *captured)
			}
			request := (*captured)[0]
			if request.method != tc.method || request.path != tc.path {
				t.Fatalf("request = %s %s, want %s %s", request.method, request.path, tc.method, tc.path)
			}
			if tc.key != "" {
				got, _ := json.Marshal(request.body[tc.key])
				want, _ := json.Marshal(tc.want)
				if string(got) != string(want) {
					t.Fatalf("%s = %s, want %s", tc.key, got, want)
				}
			}
			if len(tc.members) > 0 && tc.action != channel.ManageInvite {
				if len(result.Affected) != len(tc.members) {
					t.Fatalf("affected = %#v", result.Affected)
				}
			}
		})
	}
}

func TestAdapterInviteFallsBackToInvitation(t *testing.T) {
	adapter, captured := testManageAdapter(t, func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasPrefix(request.URL.Path, "/api/chatroom/invite/") {
			testReceipt(writer)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"code":-1,"message":"群人数超过40人"}`)
	})
	_, err := adapter.Manage(context.Background(), channel.ManageRequest{
		Target: manageGroup(adapter.ID()), Action: channel.ManageInvite,
		Members: []string{"wxid_a"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*captured) != 2 ||
		(*captured)[0].path != "/api/chatroom/members/room@chatroom" ||
		(*captured)[1].path != "/api/chatroom/invite/room@chatroom" {
		t.Fatalf("requests = %#v", *captured)
	}
}

func TestAdapterListMembers(t *testing.T) {
	adapter, _ := testManageAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `{"code":0,"data":{"result":{"list":[{"username":"wxid_a","nickname":"甲","display_name":"群名片"}]}}}`)
	})
	result, err := adapter.Manage(context.Background(), channel.ManageRequest{
		Target: manageGroup(adapter.ID()), Action: channel.ManageListMembers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Members) != 1 || result.Members[0].ID != "wxid_a" ||
		result.Members[0].Name != "甲" || result.Members[0].DisplayName != "群名片" {
		t.Fatalf("members = %#v", result.Members)
	}
}

func TestAdapterRejectsMute(t *testing.T) {
	adapter, captured := testManageAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	_, err := adapter.Manage(context.Background(), channel.ManageRequest{
		Target: manageGroup(adapter.ID()), Action: channel.ManageMute,
		Members: []string{"wxid_a"}, Duration: 60,
	})
	if !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
	if len(*captured) != 0 {
		t.Fatalf("mute reached Core: %#v", *captured)
	}
}

func TestAdapterRecallOwnMessage(t *testing.T) {
	adapter, bodies, paths := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	receipt, err := adapter.Send(context.Background(), channel.Outbound{
		Target:   channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom", ChatType: channel.ChatGroup},
		Segments: channel.TextSegments("稍后撤回"),
	})
	if err != nil {
		t.Fatal(err)
	}
	message, ok := receipt.Primary()
	if !ok {
		t.Fatal("send receipt did not report a platform message")
	}
	if len(message.RestoreData) == 0 {
		t.Fatal("send receipt did not carry adapter restore data")
	}
	err = adapter.Recall(context.Background(), channel.RecallRequest{
		Target:  channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom", ChatType: channel.ChatGroup},
		Message: message,
		Reason:  "self recall",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(*paths) != 2 || (*paths)[1] != "/api/message/revoke" {
		t.Fatalf("paths = %#v", *paths)
	}
	body := (*bodies)[1]
	if body["receiver"] != "room@chatroom" || body["new_id"] != float64(8) ||
		body["client_id"] != float64(9) {
		t.Fatalf("revoke body = %#v", body)
	}
}

func TestAdapterRecallRejectsMissingReceipt(t *testing.T) {
	adapter, bodies, _ := testAdapter(t, func(writer http.ResponseWriter, _ *http.Request) {
		testReceipt(writer)
	})
	err := adapter.Recall(context.Background(), channel.RecallRequest{
		Target:  channel.Conversation{ChannelID: adapter.ID(), ID: "room@chatroom"},
		Message: channel.MessageRef{ChannelID: adapter.ID(), ID: "8"},
	})
	if !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("error = %v", err)
	}
	if len(*bodies) != 0 {
		t.Fatalf("invalid recall reached Core: %#v", *bodies)
	}
}

func TestTranslateIncomingMessage(t *testing.T) {
	event, ok := Translate(core.Incoming{
		CoreNewID: "99", MessageType: "1",
		Body: "@机器人 你好", ChatType: "group", RoomID: "room@chatroom",
		SenderID: "wxid_a", SenderName: "张三", Remind: []string{"wxid_bot"},
		QuoteSenderID: "wxid_bot", Timestamp: time.Unix(1700000000, 0),
		RawJSON: `{"type":1}`,
	}, core.Account{Username: "wxid_bot"})
	if !ok {
		t.Fatal("message was skipped")
	}
	if event.Type != channel.EventMessageCreated || event.ChannelID != DefaultChannel {
		t.Fatalf("event = %#v", event)
	}
	if event.Conversation.ID != "room@chatroom" || event.Conversation.ChatType != channel.ChatGroup {
		t.Fatalf("conversation = %#v", event.Conversation)
	}
	if event.Message == nil || event.Message.Ref.ID != "99" || event.Message.PlainText() != "@机器人 你好" {
		t.Fatalf("message = %#v", event.Message)
	}
	if !event.Message.MentionedBot || !event.Message.QuotedBot || len(event.Message.Mentions) != 1 {
		t.Fatalf("message flags = %#v", event.Message)
	}
	if event.Sender.ID != "wxid_a" || event.Sender.Name != "张三" {
		t.Fatalf("sender = %#v", event.Sender)
	}
}

func TestTranslateSkipsReceiptsAndKeepsSystemMessages(t *testing.T) {
	if _, ok := Translate(core.Incoming{MessageType: "51"}, core.Account{}); ok {
		t.Fatal("read receipt was translated as a message")
	}
	event, ok := Translate(core.Incoming{
		MessageType: "10002", Body: "你撤回了一条消息", SenderID: "wxid_a",
		Timestamp: time.Unix(1700000000, 0), RawJSON: `{"type":10002}`,
	}, core.Account{})
	if !ok || event.Type != channel.EventMessageCreated || event.Message == nil ||
		event.Message.Kind != channel.MessageKindSystem ||
		event.Message.Passthrough == nil || event.Message.Passthrough.Format != "wechat.raw" {
		t.Fatalf("system event = %#v, %v", event, ok)
	}
}

type collectingSink struct {
	events []channel.Event
	err    error
}

func (s *collectingSink) Submit(_ context.Context, event channel.Event) error {
	if s.err != nil {
		return s.err
	}
	s.events = append(s.events, event)
	return nil
}

func TestAdapterRunTranslatesStream(t *testing.T) {
	payload := `{"code":0,"data":{"new_message":{"id":12,"new_id":99,"content":{"value":"你好"},"create_time":1700000000,"sender":{"value":"wxid_a"},"receiver":{"value":"wxid_bot"},"type":1}}}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: "+payload+"\n\n")
	}))
	defer server.Close()
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	adapter := New(client, fakeLogin{status: core.LoginStatus{
		Account: core.Account{Username: "wxid_bot", Online: true},
	}})
	sink := &collectingSink{}
	if err := adapter.Run(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 2 {
		t.Fatalf("events = %#v", sink.events)
	}
	if sink.events[0].Type != channel.EventAccountStatus || sink.events[0].Account == nil ||
		sink.events[0].Account.State != channel.AccountOnline {
		t.Fatalf("status event = %#v", sink.events[0])
	}
	if sink.events[1].Message == nil || sink.events[1].Message.Ref.ID != "99" {
		t.Fatalf("event = %#v", sink.events[1])
	}
}

func TestAdapterRunReportsOfflineWhenLoginFails(t *testing.T) {
	payload := `{"code":0,"data":{"new_message":{"id":12,"new_id":99,"content":{"value":"你好"},"create_time":1700000000,"sender":{"value":"wxid_a"},"receiver":{"value":"wxid_bot"},"type":1}}}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: "+payload+"\n\n")
	}))
	defer server.Close()
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	adapter := New(client, fakeLogin{err: errors.New("core is restarting")})
	sink := &collectingSink{}
	if err := adapter.Run(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	if len(sink.events) != 2 {
		t.Fatalf("events = %#v", sink.events)
	}
	status := sink.events[0].Account
	if sink.events[0].Type != channel.EventAccountStatus || status == nil ||
		status.State != channel.AccountOffline || !strings.Contains(status.Reason, "core is restarting") {
		t.Fatalf("status event = %#v", sink.events[0])
	}
}

func TestAdapterRunStopsOnSinkFailure(t *testing.T) {
	payload := `{"code":0,"data":{"new_message":{"id":12,"new_id":99,"content":{"value":"你好"},"create_time":1700000000,"sender":{"value":"wxid_a"},"receiver":{"value":"wxid_bot"},"type":1}}}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(writer, "data: "+payload+"\n\n")
	}))
	defer server.Close()
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	adapter := New(client, fakeLogin{})
	want := errors.New("sink full")
	err := adapter.Run(context.Background(), &collectingSink{err: want})
	if !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
}

func TestAdapterAccountAndCapabilities(t *testing.T) {
	adapter := New(nil, fakeLogin{status: core.LoginStatus{
		Account: core.Account{Username: "wxid_bot", Nickname: "机器人", Online: true},
	}})
	account, err := adapter.Account(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if account.ID != "wxid_bot" || account.Name != "机器人" || !account.Online {
		t.Fatalf("account = %#v", account)
	}
	caps := adapter.Capabilities()
	if caps.Send.Text.Support != channel.Supported ||
		caps.Send.Mention.Support != channel.Conditional ||
		caps.Send.Reply.Support != channel.Supported ||
		caps.Send.Image.Support != channel.Supported ||
		caps.Send.PassThrough.Support != channel.Unsupported ||
		caps.Session.RecallOwn.Support != channel.Supported {
		t.Fatalf("capabilities = %#v", caps)
	}
	if constraints := caps.Send.Image.Constraints; constraints == nil ||
		len(constraints.MediaSources) != 2 ||
		constraints.MediaSources[0] != channel.MediaSourceURL ||
		constraints.MediaSources[1] != channel.MediaSourceBlob {
		t.Fatalf("image constraints = %#v", constraints)
	}
	if caps.Receive.Image.Support != channel.Conditional ||
		caps.Receive.Voice.Support != channel.Conditional ||
		caps.Receive.File.Support != channel.Unsupported ||
		caps.Receive.Video.Support != channel.Unsupported {
		t.Fatalf("receive capabilities = %#v", caps.Receive)
	}
	if caps.Manage.Invite.Support != channel.Conditional ||
		caps.Manage.SetAdmin.Support != channel.Conditional ||
		caps.Manage.Mute.Support != channel.Unsupported ||
		caps.Manage.UnmuteAll.Support != channel.Unsupported ||
		caps.Manage.Leave.Support != channel.Supported ||
		caps.Manage.ListMembers.Support != channel.Supported {
		t.Fatalf("manage capabilities = %#v", caps.Manage)
	}
	if role := caps.Manage.SetAdmin.Constraints; role == nil || role.RequiresPlatformRole != "owner" {
		t.Fatalf("setAdmin constraints = %#v", role)
	}
}

func TestAdapterReportsUnavailableWithoutCore(t *testing.T) {
	adapter := New(nil, fakeLogin{})
	_, err := adapter.Send(context.Background(), channel.Outbound{
		Target:   channel.Conversation{ChannelID: adapter.ID(), ID: "wxid_peer"},
		Segments: channel.TextSegments("hi"),
	})
	if !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
}

func TestReceiptIDFallsBackToClientID(t *testing.T) {
	got := receiptID(core.Receipt{ClientID: "abc"})
	if got != "client:abc" {
		t.Fatalf("receipt id = %q", got)
	}
	if got := receiptID(core.Receipt{}); got != "" {
		t.Fatalf("empty receipt id = %q", got)
	}
}

type fakeBlobStore struct {
	data []byte
	meta channel.BlobMeta
}

func (s *fakeBlobStore) Put(_ context.Context, data []byte, meta channel.BlobMeta) (channel.Blob, error) {
	s.data = append([]byte(nil), data...)
	s.meta = meta
	return channel.Blob{ID: "blob_0123456789abcdef0123456789abcdef", Name: meta.Name, MIME: meta.MIME, Size: int64(len(data))}, nil
}

func (s *fakeBlobStore) Open(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(string(s.data))), nil
}

func TestTranslateStagesInboundImageAsBlob(t *testing.T) {
	imageBytes := []byte("\x89PNG\r\n\x1a\nfixture")
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "image/png")
		_, _ = writer.Write(imageBytes)
	}))
	defer server.Close()
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	store := &fakeBlobStore{}
	event, ok := translateMessage(context.Background(), client, store, core.Incoming{
		CoreNewID: "99", MessageType: "3", SenderID: "wxid_a",
		Timestamp: time.Unix(1700000000, 0),
		RawJSON:   `{"content":"<msg><img cdnbigimgurl=\"file-id\" aeskey=\"key\" length=\"8\"/></msg>","type":3}`,
	}, core.Account{})
	if !ok || event.Message == nil {
		t.Fatalf("event = %#v, %v", event, ok)
	}
	if string(store.data) != string(imageBytes) || store.meta.MIME != "image/png" {
		t.Fatalf("staged = %q, %#v", store.data, store.meta)
	}
	var text, image *channel.Segment
	for index := range event.Message.Segments {
		switch event.Message.Segments[index].Type {
		case channel.SegmentText:
			text = &event.Message.Segments[index]
		case channel.SegmentImage:
			image = &event.Message.Segments[index]
		}
	}
	if text == nil || text.Text != "[图片]" {
		t.Fatalf("text segment = %#v", text)
	}
	if image == nil || image.Media == nil || image.Media.Source != channel.MediaSourceBlob ||
		image.Media.BlobID != "blob_0123456789abcdef0123456789abcdef" ||
		image.Media.Size != int64(len(imageBytes)) || image.Media.MIME != "image/png" {
		t.Fatalf("image segment = %#v", image)
	}
}

func TestTranslateStagesInboundVoiceAsBlob(t *testing.T) {
	voiceBytes := []byte("#!SILK_V3fixture")
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "audio/silk")
		_, _ = writer.Write(voiceBytes)
	}))
	defer server.Close()
	client := core.NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	store := &fakeBlobStore{}
	event, ok := translateMessage(context.Background(), client, store, core.Incoming{
		CoreNewID: "99", MessageType: "34", SenderID: "wxid_a",
		Timestamp: time.Unix(1700000000, 0),
		RawJSON:   `{"content":"<msg><voicemsg length=\"17\" voicelength=\"2400\" voiceformat=\"4\"/></msg>","type":34}`,
	}, core.Account{})
	if !ok || event.Message == nil {
		t.Fatalf("event = %#v, %v", event, ok)
	}
	if string(store.data) != string(voiceBytes) || store.meta.MIME != "audio/silk" {
		t.Fatalf("staged = %q, %#v", store.data, store.meta)
	}
	var voice *channel.Segment
	for index := range event.Message.Segments {
		if event.Message.Segments[index].Type == channel.SegmentVoice {
			voice = &event.Message.Segments[index]
		}
	}
	if voice == nil || voice.Media == nil || voice.Media.Source != channel.MediaSourceBlob ||
		voice.Media.Duration != 2 || voice.Media.Format != "4" {
		t.Fatalf("voice segment = %#v", voice)
	}
}
