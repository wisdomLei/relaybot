package dispatch

import (
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// DeliveryKind is the path a message takes to a plugin. A plugin that declares
// both a trigger and message.created receives two independent deliveries.
type DeliveryKind string

const (
	DeliveryTrigger  DeliveryKind = "trigger"
	DeliveryObserver DeliveryKind = "observer"
)

// Delivery is the host's dispatch view after wake evaluation and identity
// scoping. Body and Mentions already have the wake @ removed; Quote is complete.
// Segments keep the current message's media as blob placeholders.
type Delivery struct {
	Kind         DeliveryKind
	ChannelID    channel.ChannelID
	Conversation channel.Conversation
	MessageID    int64
	ExternalID   string
	Sender       channel.Actor
	Body         string
	Segments     []channel.Segment
	Mentions     []channel.Actor
	Quote        *channel.Quote
	Trigger      string
	Args         string
	// TriggeredPlugin is the plugin that won trigger matching, if any. It is
	// the same value observers see and the host persists on the message.
	TriggeredPlugin string
	WakeReason      string
	ReceivedAt      time.Time
}

// RecallDelivery is one message.recalled notification. It is notification-only:
// there is no trigger and no reply. The recalled message body is deliberately
// absent; a subscriber that needs it must call history.get and check the
// recalled flag.
type RecallDelivery struct {
	ChannelID    channel.ChannelID
	Conversation channel.Conversation
	MessageID    int64
	ExternalID   string
	Sender       channel.Actor
	Operator     channel.Actor
	Reason       string
	OccurredAt   time.Time
}

// BotCommand is one owner /bot command. Command is the text after /bot with
// leading whitespace removed.
type BotCommand struct {
	ChannelID      channel.ChannelID
	ConversationID string
	ChatType       channel.ChatType
	SenderID       string
	Command        string
}
