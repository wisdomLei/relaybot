package protocol

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/chatroom"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/contact"
	sdkmessage "github.com/golemwx/sdk/message"
)

func TestGroupCommandRoundTripPreservesDirection(t *testing.T) {
	occurred := time.Date(2026, 11, 22, 10, 30, 0, 0, time.UTC)
	original := command.Invocation{
		Tokens: []string{"echo", "你好"},
		Raw:    "/echo 你好",
		Owner:  true,
		Message: &sdkmessage.Message{
			ID:      42,
			Type:    sdkmessage.TypeText,
			Content: "/echo 你好",
			Raw:     []byte("/echo 你好"),
			Sender:  contact.Contact{Username: "123@chatroom", Kind: contact.KindRoom},
			Receiver: contact.Contact{
				Username: "wxid_bot", Kind: contact.KindSelf, Nickname: "机器人",
			},
			Member: &chatroom.Member{
				Username: "wxid_alice", Chatroom: "123@chatroom", DisplayName: "Alice", Nickname: "A",
			},
			Timestamp: occurred,
			Data:      &sdkmessage.Text{},
		},
	}
	dto := CommandToDTO(original)
	encoded, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal command: %v", err)
	}
	var restored CommandInvocationDTO
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatalf("unmarshal command: %v", err)
	}
	value, err := restored.ToSDK()
	if err != nil {
		t.Fatalf("ToSDK: %v", err)
	}
	if value.Raw != original.Raw || value.Owner != original.Owner {
		t.Fatalf("invocation mismatch: %+v", value)
	}
	if strings.Join(value.Tokens, "|") != "echo|你好" {
		t.Fatalf("tokens mismatch: %#v", value.Tokens)
	}
	message := value.Message
	if message == nil {
		t.Fatal("message is nil")
	}
	if message.Sender.Username != "123@chatroom" || message.Sender.Kind != contact.KindRoom {
		t.Fatalf("sender mismatch: %+v", message.Sender)
	}
	if message.Receiver.Username != "wxid_bot" || message.Receiver.Kind != contact.KindSelf {
		t.Fatalf("receiver mismatch: %+v", message.Receiver)
	}
	if message.Member == nil || message.Member.Username != "wxid_alice" {
		t.Fatalf("member mismatch: %+v", message.Member)
	}
	if message.Type != sdkmessage.TypeText || string(message.Raw) != "/echo 你好" {
		t.Fatalf("message mismatch: %+v", message)
	}
	if _, ok := message.Data.(*sdkmessage.Text); !ok {
		t.Fatalf("data is %T, want *message.Text", message.Data)
	}
}

func TestPrivateMessageRoundTrip(t *testing.T) {
	original := &sdkmessage.Message{
		ID:        7,
		Type:      sdkmessage.TypeText,
		Content:   "echo hi",
		Sender:    contact.Contact{Username: "wxid_alice", Kind: contact.KindPersonal},
		Receiver:  contact.Contact{Username: "wxid_bot", Kind: contact.KindSelf},
		Timestamp: time.Date(2026, 1, 2, 3, 4, 5, 0, time.Local),
		Data:      &sdkmessage.Text{},
	}
	dto := MessageToDTO(original)
	value, err := dto.ToSDK()
	if err != nil {
		t.Fatalf("ToSDK: %v", err)
	}
	if value.Sender.Kind != contact.KindPersonal || value.Sender.Username != "wxid_alice" {
		t.Fatalf("sender mismatch: %+v", value.Sender)
	}
	if value.Member != nil {
		t.Fatalf("unexpected member: %+v", value.Member)
	}
	if value.Timestamp.Unix() != original.Timestamp.Unix() {
		t.Fatalf("timestamp mismatch: %v", value.Timestamp)
	}
}

func TestMessageDataUnsupportedAndOversized(t *testing.T) {
	value := &MessageDTO{Data: &TextDataDTO{Kind: "image"}}
	if _, err := value.ToSDK(); err == nil {
		t.Fatal("expected unsupported data kind error")
	}
	large := &CapabilityRequestDTO{
		Name:    "relaybot.keyword.invoke.v1",
		Payload: make([]byte, capability.MaxInlineSize+1),
	}
	if _, err := large.ToSDK(); err == nil {
		t.Fatal("expected oversized payload error")
	}
	result := &CapabilityResultDTO{Payload: make([]byte, capability.MaxInlineSize+1)}
	if _, err := result.ToSDK(); err == nil {
		t.Fatal("expected oversized result error")
	}
}

func TestCapabilityRoundTrip(t *testing.T) {
	request := capability.Request{
		Name: "relaybot.keyword.invoke.v1", ContentType: "application/json",
		Payload: []byte(`{"keyword":"echo"}`),
	}
	dto := CapabilityRequestToDTO(request)
	value, err := dto.ToSDK()
	if err != nil {
		t.Fatalf("request ToSDK: %v", err)
	}
	if value.Name != request.Name || string(value.Payload) != string(request.Payload) {
		t.Fatalf("request mismatch: %+v", value)
	}
	result := capability.Result{ContentType: "text/plain", Payload: []byte("ok")}
	restored, err := CapabilityResultToDTO(result).ToSDK()
	if err != nil {
		t.Fatalf("result ToSDK: %v", err)
	}
	if restored.ContentType != "text/plain" || string(restored.Payload) != "ok" {
		t.Fatalf("result mismatch: %+v", restored)
	}
}

func TestErrorMapping(t *testing.T) {
	original := sdk.NewError(sdk.CategoryUnavailable, "messages.send_text", "core is offline")
	dto := ErrorFromSDK(original)
	if dto == nil {
		t.Fatal("error DTO is nil")
	}
	restored := dto.ToSDK()
	if restored.Category != sdk.CategoryUnavailable || restored.Operation != "messages.send_text" {
		t.Fatalf("error mismatch: %+v", restored)
	}
	if ErrorFromSDK(nil) != nil {
		t.Fatal("nil error should map to nil")
	}
	if (*ErrorDTO)(nil).ToSDK() != nil {
		t.Fatal("nil DTO should map to nil")
	}
}

func TestDescriptorRequiresValidID(t *testing.T) {
	if _, err := DescriptorFromJSON(nil); err == nil {
		t.Fatal("expected empty descriptor error")
	}
	raw := []byte(`{"Metadata":{"ID":"../bad"}}`)
	if _, err := DescriptorFromJSON(raw); err == nil {
		t.Fatal("expected invalid id error")
	}
	good := []byte(`{"Metadata":{"ID":"echo","Name":"Echo"},"Capabilities":[{"Name":"relaybot.keyword.invoke.v1"}]}`)
	descriptor, err := DescriptorFromJSON(good)
	if err != nil {
		t.Fatalf("valid descriptor: %v", err)
	}
	if descriptor.Metadata.ID != "echo" || len(descriptor.Capabilities) != 1 {
		t.Fatalf("descriptor mismatch: %+v", descriptor)
	}
}
