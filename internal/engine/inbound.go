package engine

import (
	"encoding/json"
	"strings"
	"time"

	"relaybot/channel"
)

// Inbound is the engine's platform-independent message envelope. Everything
// here comes from the adapter's neutral event: the host never sees platform
// type codes or vendor message identifiers.
//
// RoomID, SenderID and the mention list are channel-scoped host identities
// ("qq:123"), so two platforms can share an external id without merging their
// history, ACL, roles or plugin state. The Wire* fields keep the adapter's
// native ids for outbound calls; they are never persisted.
type Inbound struct {
	ChannelID  channel.ChannelID
	EventID    string
	ExternalID string

	Kind        channel.MessageKind
	Segments    []channel.Segment
	Passthrough *channel.Passthrough
	ReplyTo     *channel.MessageRef
	Quote       *channel.Quote
	RestoreData json.RawMessage
	Mentions    []channel.Actor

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
	MentionedBot  bool
	QuotedBot     bool

	WireRoomID     string
	WireSenderID   string
	WireReceiverID string
	WireMentions   []string
	scoped         bool
}

func (m Inbound) mentions() []string {
	if m.WireMentions != nil {
		return m.WireMentions
	}
	ids := make([]string, 0, len(m.Mentions))
	for _, mention := range m.Mentions {
		ids = append(ids, mention.ID)
	}
	return ids
}

func (m Inbound) wireRoomID() string {
	if m.WireRoomID != "" {
		return m.WireRoomID
	}
	return m.RoomID
}

func (m Inbound) wireSenderID() string {
	if m.WireSenderID != "" {
		return m.WireSenderID
	}
	return m.SenderID
}

func (m Inbound) MentionedFor(account channel.Account) bool {
	if m.MentionedBot {
		return true
	}
	if account.ID == "" {
		return false
	}
	for _, mention := range m.mentions() {
		if mention == account.ID {
			return true
		}
	}
	return false
}

func (m Inbound) QuotedBotFor(account channel.Account) bool {
	if m.QuotedBot {
		return true
	}
	return account.ID != "" && m.Quote != nil && m.Quote.Sender.ID == account.ID
}

func inboundFromEvent(event channel.Event) (Inbound, bool) {
	if event.Type != channel.EventMessageCreated || event.Message == nil {
		return Inbound{}, false
	}
	message := event.Message
	kind := message.Kind
	if kind == "" {
		kind = channel.MessageKindChat
	}
	incoming := Inbound{
		ChannelID:    event.ChannelID,
		EventID:      event.ID,
		ExternalID:   firstNonEmpty(message.Ref.ID, event.ID),
		Kind:         kind,
		Segments:     append([]channel.Segment(nil), message.Segments...),
		Passthrough:  message.Passthrough,
		ReplyTo:      message.ReplyTo,
		Quote:        message.Quote,
		RestoreData:  message.Ref.RestoreData,
		Mentions:     append([]channel.Actor(nil), message.Mentions...),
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
	incoming.MessageType = messageTypeFor(kind, incoming.Segments)
	return incoming, true
}

// messageTypeFor is the neutral business label shown in the console and passed
// to plugins. A mixed message keeps its ordered segments; the label is only a
// convenience, never a routing decision.
func messageTypeFor(kind channel.MessageKind, segments []channel.Segment) string {
	if kind == channel.MessageKindSystem {
		return "system"
	}
	if kind == channel.MessageKindNotice {
		return "notice"
	}
	seen := ""
	mixed := false
	for _, segment := range segments {
		value := string(segment.Type)
		if segment.Type == channel.SegmentText {
			value = "text"
		}
		if value == "" {
			continue
		}
		if seen == "" {
			seen = value
			continue
		}
		if seen != value {
			mixed = true
		}
	}
	if mixed {
		return "mixed"
	}
	if seen == "" {
		return "text"
	}
	return seen
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func groupRoomID(conversation channel.Conversation) string {
	if conversation.ChatType == channel.ChatGroup {
		return conversation.ID
	}
	return ""
}
