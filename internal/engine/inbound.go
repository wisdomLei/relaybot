package engine

import (
	"strings"
	"time"

	"relaybot/channel"
)

// Inbound is the engine's platform-independent message envelope. Native fields
// are transitional: they keep the existing WeChat media and memory pipeline
// working until that parsing moves fully into the adapter.
//
// RoomID, SenderID and ReceiverID are channel-scoped for non-legacy channels
// ("qq:bot/123"), so two platforms can share an external id without merging
// their history, ACL, roles or plugin state. Native* keeps the ids the adapter
// must use on the wire.
type Inbound struct {
	ChannelID channel.ChannelID
	EventID   string

	CoreKey       string
	CoreID        string
	CoreNewID     string
	Body          string
	MessageType   string
	Timestamp     time.Time
	ChatType      string
	RoomID        string
	RoomName      string
	SenderID      string
	SenderName    string
	ReceiverID    string
	ReceiverName  string
	Remind        []string
	MentionedBot  bool
	QuotedBot     bool
	QuoteSenderID string
	QuoteText     string
	RawJSON       string

	NativeRoomID     string
	NativeSenderID   string
	NativeReceiverID string
	NativeRemind     []string
	scoped           bool
}

func (m Inbound) mentions() []string {
	if m.NativeRemind != nil {
		return m.NativeRemind
	}
	return m.Remind
}

func (m Inbound) nativeRoomID() string {
	if m.NativeRoomID != "" {
		return m.NativeRoomID
	}
	return m.RoomID
}

func (m Inbound) nativeSenderID() string {
	if m.NativeSenderID != "" {
		return m.NativeSenderID
	}
	return m.SenderID
}

func (m Inbound) MentionedFor(account channel.Account) bool {
	if m.MentionedBot {
		return true
	}
	if account.ID != "" && m.RoomID == "" {
		return true
	}
	if account.ID != "" {
		for _, reminded := range m.mentions() {
			if reminded == account.ID {
				return true
			}
		}
	}
	return false
}

func (m Inbound) QuotedBotFor(account channel.Account) bool {
	if m.QuotedBot {
		return true
	}
	return account.ID != "" && m.QuoteSenderID == account.ID
}

func inboundFromEvent(event channel.Event) (Inbound, bool) {
	if event.Type != channel.EventMessageCreated || event.Message == nil {
		return Inbound{}, false
	}
	message := event.Message
	incoming := Inbound{
		ChannelID:    event.ChannelID,
		EventID:      event.ID,
		Body:         message.PlainText(),
		Timestamp:    event.OccurredAt,
		ChatType:     string(event.Conversation.ChatType),
		RoomID:       groupRoomID(event.Conversation),
		RoomName:     event.Conversation.Name,
		SenderID:     event.Sender.ID,
		SenderName:   event.Sender.Name,
		MentionedBot: message.MentionedBot,
		QuotedBot:    message.QuotedBot,
	}
	if message.Native != nil {
		incoming.CoreKey = message.Native.Key
		incoming.CoreID = message.Native.ID
		incoming.CoreNewID = message.Native.NewID
		incoming.MessageType = message.Native.Type
		incoming.RawJSON = message.Native.Raw
		incoming.ReceiverID = message.Native.ReceiverID
		incoming.ReceiverName = message.Native.ReceiverName
		incoming.QuoteSenderID = message.Native.QuoteSenderID
		incoming.QuoteText = message.Native.QuoteText
		if incoming.RoomName == "" {
			incoming.RoomName = message.Native.RoomName
		}
	}
	// Extension events carry no Core ids. The host still needs a stable,
	// channel-scoped identity for dedupe and persistence, so fall back to the
	// event id namespaced by channel.
	if incoming.CoreKey == "" && event.ID != "" {
		incoming.CoreKey = string(event.ChannelID) + ":" + event.ID
	}
	if incoming.MessageType == "" {
		incoming.MessageType = "text"
	}
	for _, mention := range message.Mentions {
		if strings.TrimSpace(mention.ID) != "" {
			incoming.Remind = append(incoming.Remind, mention.ID)
		}
	}
	return incoming, true
}

func groupRoomID(conversation channel.Conversation) string {
	if conversation.ChatType == channel.ChatGroup {
		return conversation.ID
	}
	return ""
}
