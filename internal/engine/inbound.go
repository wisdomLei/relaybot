package engine

import (
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/dispatch"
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
	Mentions    []channel.Actor

	// TriggeredPlugin is host-derived dispatch metadata. Adapters never set it.
	TriggeredPlugin  string
	TriggerArgs      string
	DispatchBody     string
	DispatchMentions []channel.Actor
	WakeReason       string
	// BotCommand and IsBotCommand are set only for an owner /bot message.
	BotCommand   string
	IsBotCommand bool

	Body         string
	MessageType  string
	Timestamp    time.Time
	ChatType     string
	RoomID       string
	RoomName     string
	SenderID     string
	SenderName   string
	ReceiverID   string
	ReceiverName string
	MentionedBot bool
	QuotedBot    bool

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
	botID := dispatch.ScopeBotID(m.ChannelID, account.ID)
	if botID == "" {
		return false
	}
	for _, mention := range m.Mentions {
		if mention.ID == botID {
			return true
		}
	}
	return false
}

func (m Inbound) QuotedBotFor(account channel.Account) bool {
	botID := dispatch.ScopeBotID(m.ChannelID, account.ID)
	return botID != "" && m.Quote != nil && m.Quote.Sender.ID == botID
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
