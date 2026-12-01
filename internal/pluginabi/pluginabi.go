// Package pluginabi is the platform-owned model of the legacy Go plugin ABI.
//
// The wire contract itself is implemented by the plugin runtime adapter
// (adapters/golemplugin), which converts these types to and from the vendor
// SDK. Keeping the model here lets the engine, router, store and panel stay
// free of any adapter or vendor import while plugins written against the
// legacy SDK keep working unchanged.
package pluginabi

import (
	"fmt"
	"time"
)

// Category is the stable error class that crosses the plugin boundary.
type Category int

const (
	CategoryUnknown Category = iota
	CategoryInvalidArgument
	CategoryPermissionDenied
	CategoryNotFound
	CategoryFailedPrecondition
	CategoryResourceExhausted
	CategoryUnimplemented
	CategoryDeadlineExceeded
	CategoryCanceled
	CategoryUnavailable
	CategoryInternal
)

// WriteOutcome says whether a side-effecting write happened. It mirrors the
// legacy wire enum so an adapter can convert without a translation table.
type WriteOutcome int

const (
	OutcomeUnspecified WriteOutcome = iota
	OutcomeNotApplicable
	OutcomeSucceeded
	OutcomeFailed
	OutcomeUnknown
)

// Error is a sanitized business error passed between the platform and the
// plugin runtime. Callers branch on Category and Outcome, never on Reason.
type Error struct {
	Category   Category
	Operation  string
	Outcome    WriteOutcome
	Reason     string
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Operation == "" {
		return e.Reason
	}
	if e.Reason == "" {
		return fmt.Sprintf("%s: category %d", e.Operation, e.Category)
	}
	return e.Operation + ": " + e.Reason
}

// NewError builds an error without side effects.
func NewError(category Category, operation, reason string) *Error {
	return &Error{Category: category, Operation: operation, Outcome: OutcomeNotApplicable, Reason: reason}
}

// Metadata identifies a plugin.
type Metadata struct {
	ID          string
	Name        string
	Description string
	Author      string
	Version     string
}

// SubscriptionTopic names an event topic a plugin observes or consumes.
type SubscriptionTopic string

const (
	TopicMessage  SubscriptionTopic = "message"
	TopicContact  SubscriptionTopic = "contact"
	TopicChatroom SubscriptionTopic = "chatroom"
	TopicMember   SubscriptionTopic = "member"
	TopicAccount  SubscriptionTopic = "account"
)

// SubscriptionMode is observe (passive) or consume (participates in the chain).
type SubscriptionMode uint8

const (
	ModeUnknown SubscriptionMode = iota
	ModeObserve
	ModeConsume
)

type Subscription struct {
	Topic    SubscriptionTopic
	Mode     SubscriptionMode
	Priority int
}

// Scope is a command's authorization scope.
type Scope uint8

const (
	ScopeUnknown Scope = iota
	ScopeUser
	ScopeOwner
)

// ValueType is the declared type of a command argument.
type ValueType string

const (
	TypeString   ValueType = "string"
	TypeInt      ValueType = "int"
	TypeFloat    ValueType = "float"
	TypeBool     ValueType = "bool"
	TypeDuration ValueType = "duration"
	TypeEnum     ValueType = "enum"
	TypeMap      ValueType = "map"
)

// Argument describes one command argument.
type Argument struct {
	Name       string
	Short      string
	Positional bool
	Type       ValueType
	Required   bool
	Repeated   bool
	Default    string
	Enum       []string
	Help       string
}

// Node is one node of the command tree reported by a plugin.
type Node struct {
	Name      string
	Aliases   []string
	Help      string
	Scope     Scope
	Arguments []Argument
	Children  []Node
}

// Schema is the complete command tree reported by a plugin.
type Schema struct {
	Roots []Node
}

// MaxInlineSize is the largest inline capability payload.
const MaxInlineSize = 256 << 10

// CapabilitySpec describes one capability a plugin provides.
type CapabilitySpec struct {
	Name          string
	Description   string
	InputType     string
	OutputType    string
	MaxInlineSize int
}

// CapabilityRequest is one cross-plugin capability call.
type CapabilityRequest struct {
	Name        string
	ContentType string
	Payload     []byte
}

// CapabilityResult is a bounded inline result.
type CapabilityResult struct {
	ContentType string
	Payload     []byte
}

// Descriptor is what a plugin reports about itself. Field names and shapes
// match the legacy wire so the stored JSON and the panel stay unchanged.
type Descriptor struct {
	Metadata      Metadata
	Subscriptions []Subscription
	Commands      Schema
	Capabilities  []CapabilitySpec
	HasConfig     bool
	DefaultConfig []byte
}

// ContactKind classifies a contact.
type ContactKind uint8

const (
	ContactUnknown ContactKind = iota
	ContactPersonal
	ContactRoom
	ContactOfficial
	ContactSelf
)

// Contact is a contact snapshot carried by a command invocation.
type Contact struct {
	Username string
	Kind     ContactKind
	Nickname string
	Remark   string
}

// Member is the actual speaker inside a group conversation.
type Member struct {
	Username    string
	Chatroom    string
	DisplayName string
	Nickname    string
}

// MessageType is the business type of a message.
type MessageType uint8

const (
	MessageUnknown MessageType = iota
	MessageText
	MessageImage
	MessageVoice
	MessageVideo
	MessageEmoji
	MessageLocation
	MessageApp
	MessageFile
)

// Message is the message a command invocation refers to.
type Message struct {
	ID        uint64
	Type      MessageType
	Sender    Contact
	Receiver  Contact
	Member    *Member
	Content   string
	Raw       []byte
	Timestamp time.Time
}

// Invocation is the raw command handed to a plugin.
type Invocation struct {
	Tokens  []string
	Raw     string
	Message *Message
	Owner   bool
}

// DevSession is one development-bridge attachment as shown by the panel.
type DevSession struct {
	ID           string
	PluginID     string
	Name         string
	Version      string
	HostLabel    string
	Capabilities []string
	Commands     []string
	AttachedAt   time.Time
	LastActivity time.Time
}
