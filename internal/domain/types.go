package domain

import "time"

const (
	ChatPrivate = "private"
	ChatGroup   = "group"

	DirectionInbound  = "inbound"
	DirectionOutbound = "outbound"
)

type Message struct {
	ID               int64
	ChannelID        string
	ExternalID       string
	EventID          string
	ConversationID   string
	ConversationName string
	ChatType         string
	RoomID           string
	SenderID         string
	SenderName       string
	Direction        string
	Kind             string
	MessageType      string
	Body             string
	AIText           string
	SegmentsJSON     string
	PassthroughJSON  string
	// MentionsJSON is the ordered mention list as wire-shaped JSON with
	// channel-scoped IDs. QuoteJSON is the complete quoted message (ref,
	// sender, segments, text) with adapter-private restore data stripped.
	// Empty on rows written before these columns existed.
	MentionsJSON string
	QuoteJSON    string
	// RestoreData is adapter-owned recall/reply material. The host stores it
	// verbatim for outbound messages and never exposes it to plugins or history
	// readers.
	RestoreData     string
	ReplyToID       string
	Timestamp       time.Time
	Mentioned       bool
	QuotedBot       bool
	QuoteSender     string
	QuoteText       string
	TriggeredPlugin string
	// Recall state comes from an adapter message.recalled event. The original
	// body and segments are retained; Recalled only marks them unavailable on
	// the platform.
	Recalled     bool
	RecalledAt   time.Time
	RecalledBy   string
	RecallReason string
	SendResult   string
	Ignored      bool
	IgnoreReason string
	CreatedAt    time.Time
}

type ContextMessage struct {
	SenderID   string    `json:"sender_id"`
	SenderName string    `json:"sender_name"`
	Direction  string    `json:"direction"`
	Text       string    `json:"text"`
	Timestamp  time.Time `json:"timestamp"`
}

type Sender struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type Contact struct {
	Username    string
	DisplayName string
	Kind        string
	Remark      string
}

// RoomMemberAlias carries every name a group member may be known by. The panel
// shows one of them but searches all of them.
type RoomMemberAlias struct {
	ID              string
	DisplayName     string // in-group alias set by the member
	RoomNickname    string // nickname recorded with the room roster
	ContactNickname string // the contact's own nickname
	Remark          string // the bot owner's remark for this contact
}

type Conversation struct {
	ID       string `json:"id"`
	ChatType string `json:"chat_type"`
	Title    string `json:"title,omitempty"`
}

// MessageCursor is a keyset position in (timestamp, id) order. It is not part
// of MessageFilter.where: descending and ascending readers append the
// comparison themselves because the direction flips the inequality.
type MessageCursor struct {
	Timestamp time.Time
	ID        int64
}

type MessageFilter struct {
	ChannelID      string
	ConversationID string
	// ConversationIDExact matches ConversationID as a stored identity instead
	// of also matching a resolved display name. The panel search box leaves it
	// false so a free-text name still works; plugin calls set it because the
	// plugin contract promises exact conversation filtering.
	ConversationIDExact bool
	SenderID            string
	// SenderIDs matches whole stored sender ids exactly and ORs the list. It
	// is a different field from SenderID, whose panel semantics also match a
	// resolved display name.
	SenderIDs []string
	// Types matches message_type exactly and ORs the list. An empty list does
	// not filter.
	Types []string
	// ExcludeRecalled drops rows with recalled=1; ExcludeSystem drops
	// message_type='system'.
	ExcludeRecalled bool
	ExcludeSystem   bool
	// Query matches a literal substring of body or ai_text. Messages.go picks
	// FTS or LIKE depending on the query length and index readiness.
	Query  string
	Cursor *MessageCursor
	From   time.Time
	To     time.Time
	Limit  int
	Offset int
}

type Stats struct {
	TotalMessages int64
	Inbound       int64
	Outbound      int64
	Ignored       int64
	Conversations int64
	Contacts      int64
}

type AuditEvent struct {
	ID      int64
	Actor   string
	Action  string
	Subject string
	Detail  string
	Created time.Time
}

type ErrorEvent struct {
	ID      int64
	Source  string
	Message string
	Detail  string
	Created time.Time
}
