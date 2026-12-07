// Package channel defines the platform-independent boundary between RelayBot's
// message engine and an IM adapter. Platform credentials and native message
// identifiers stay inside the adapter.
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Go: ChannelID 是“defined type”，不是 `type ChannelID = string` 别名。
// 编译器因此不会把普通 string 直接当作 ChannelID 传入，跨渠道混用会在
// 编译期暴露；同时它仍然是可比较的字符串，能直接做 map 的键。
type ChannelID string

type ChatType string

const (
	ChatPrivate ChatType = "private"
	ChatGroup   ChatType = "group"
)

// Go: 这些是哨兵错误（sentinel errors）。调用方用 errors.Is(err, ErrX)
// 判断类别，而不是比较错误字符串；适配器可以用 fmt.Errorf("...: %w", ErrX)
// 包一层，既补充上下文又保留可判断的类别。
var (
	ErrUnsupported    = errors.New("channel capability is unsupported")
	ErrInvalid        = errors.New("channel request is invalid")
	ErrPermission     = errors.New("channel permission denied")
	ErrNotFound       = errors.New("channel resource not found")
	ErrExpired        = errors.New("channel resource expired")
	ErrRateLimited    = errors.New("channel rate limited")
	ErrUnavailable    = errors.New("channel unavailable")
	ErrOutcomeUnknown = errors.New("channel send outcome unknown")
	// ErrNoQuote means a caller expected quoted content and the message has
	// none. Callers use it as a neutral "nothing to download" signal.
	ErrNoQuote = errors.New("message has no quoted content")
)

type Account struct {
	ID     string
	Name   string
	Online bool
}

// AccountState is the adapter-reported lifecycle state. Login, logout and QR
// flows stay inside the adapter; the host only consumes the state.
type AccountState string

const (
	AccountOnline    AccountState = "online"
	AccountOffline   AccountState = "offline"
	AccountLoggedOut AccountState = "logged_out"
	AccountExpired   AccountState = "expired"
)

type AccountStatus struct {
	Account Account
	State   AccountState
	Reason  string
	Since   time.Time
}

type Actor struct {
	ChannelID ChannelID
	ID        string
	Name      string
}

type Conversation struct {
	ChannelID ChannelID
	ID        string
	ChatType  ChatType
	Name      string
}

type MessageRef struct {
	ChannelID ChannelID
	ID        string
	// RestoreData is adapter-owned data needed to operate on this message
	// later. It is never surfaced to callers or AI context.
	RestoreData json.RawMessage
}

type SegmentType string

const (
	SegmentText  SegmentType = "text"
	SegmentImage SegmentType = "image"
	SegmentFile  SegmentType = "file"
	SegmentVoice SegmentType = "voice"
	SegmentVideo SegmentType = "video"
)

// MediaSource says where a media segment actually comes from. Exactly one of
// URL and BlobID is set.
type MediaSource string

const (
	MediaSourceURL  MediaSource = "url"
	MediaSourceBlob MediaSource = "blob"
)

// Media.Encoding values. Unlike Format, which stays the adapter's original
// platform code, Encoding is the platform-independent codec of a blob-backed
// file. Voice is the field's current user.
const (
	EncodingSilk  = "silk"
	EncodingAMR   = "amr"
	EncodingSPX   = "spx"
	EncodingMP3   = "mp3"
	EncodingWAV   = "wav"
	EncodingOther = "other"
)

// MediaMIMEForEncoding maps an encoding to the MIME type the host uses for it.
// The host derives MIME from this mapping instead of trusting an upload or
// download Content-Type; unknown encodings return an empty string.
func MediaMIMEForEncoding(encoding string) string {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case EncodingSilk:
		return "audio/silk"
	case EncodingAMR:
		return "audio/amr"
	case EncodingSPX:
		return "audio/speex"
	case EncodingMP3:
		return "audio/mpeg"
	case EncodingWAV:
		return "audio/wav"
	case EncodingOther:
		return "application/octet-stream"
	default:
		return ""
	}
}

// Media describes one binary attachment. State is explicit instead of assuming
// a public URL: some platforms accept a URL, others need the raw bytes, and the
// host proxies the latter through short-lived blobs.
type Media struct {
	Source MediaSource
	URL    string
	BlobID string
	Name   string
	MIME   string
	Size   int64
	// Duration is the media length in seconds. Voice segments use DurationMs
	// instead; video outbound conversion (SendVideo) still reads this field.
	Duration int
	// DurationMs is the voice-only length in milliseconds. It is zero for
	// non-voice media and for rows written before the field existed.
	DurationMs int
	// Encoding is the platform-independent codec of a blob-backed media file:
	// silk, amr, spx, mp3, wav or other. Format stays the adapter's original
	// numeric/platform code.
	Encoding  string
	Format    string
	Width     int
	Height    int
	Thumbnail *Media
	// Data is inline media bytes. The host fills it only for quoted messages
	// whose media total stays under the inline threshold; ordinary message
	// media and outbound requests only use URL or blob IDs.
	Data []byte
}

// ThumbnailURL returns a public thumbnail address when one is available.
func (m Media) ThumbnailURL() string {
	if m.Thumbnail == nil || m.Thumbnail.Source == MediaSourceBlob {
		return ""
	}
	return m.Thumbnail.URL
}

// Passthrough carries platform-specific content the host must not interpret.
// Format is adapter-namespaced, for example "wechat.appmsg".
type Passthrough struct {
	Format string
	Data   json.RawMessage
}

// Segment is one ordered piece of a message. Text and media share the same
// list, so mixed content needs no special type.
type Segment struct {
	Type  SegmentType
	Text  string
	Media *Media
}

// TextSegments is the common constructor for a plain text message.
func TextSegments(text string) []Segment {
	return []Segment{{Type: SegmentText, Text: text}}
}

type Event struct {
	ID           string
	ChannelID    ChannelID
	Type         EventType
	OccurredAt   time.Time
	Sequence     string
	Conversation Conversation
	Sender       Actor
	Message      *Message
	Account      *AccountStatus
	// Recall is set only for message.recalled. It identifies the withdrawn
	// platform message; Sender is the original author and Operator the account
	// that performed the recall.
	Recall *RecallNotice
	Raw    json.RawMessage
}

// RecallNotice is an adapter-reported platform recall. IDs are native platform
// IDs; the host maps them to its own message row before notifying plugins.
type RecallNotice struct {
	Message  MessageRef
	Sender   Actor
	Operator Actor
	Reason   string
}

// MessageKind is the adapter-decided role of a message. The host never parses
// platform type codes to infer it.
type MessageKind string

const (
	MessageKindChat   MessageKind = "chat"
	MessageKindSystem MessageKind = "system"
	MessageKindNotice MessageKind = "notice"
)

// Quote is the adapter-provided preview of the message being replied to.
// Segments is the structured form; Text is kept as a readable fallback while
// adapters migrate to segments.
type Quote struct {
	Ref      MessageRef
	Sender   Actor
	Segments []Segment
	Text     string
}

type Message struct {
	Ref          MessageRef
	Kind         MessageKind
	Segments     []Segment
	Mentions     []Actor
	MentionedBot bool
	QuotedBot    bool
	ReplyTo      *MessageRef
	Quote        *Quote
	Passthrough  *Passthrough
}

// PlainText joins every text segment. Rich replies persist this as the message
// body; adapters should use Segments when they need structure.
func (m Message) PlainText() string {
	var parts []string
	for _, segment := range m.Segments {
		if segment.Type == SegmentText && strings.TrimSpace(segment.Text) != "" {
			parts = append(parts, segment.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// Go: 接口定义在使用方（engine）需要的形状上，而不是在实现方。channel 包只
// 描述“推送事件”和“接收事件”这两个能力，适配器与 engine 各自实现一侧，
// 包之间因此不需要互相 import 具体类型。
//
// EventSource.Run 的 ctx 是取消信号：ctx.Done() 关闭时实现必须返回；
// EventSink.Submit 返回 error，让事件源能决定是否重连而不是静默丢事件。
type EventSink interface {
	Submit(context.Context, Event) error
}

// ErrBackpressure is returned by an EventSink whose ingest queue is full. The
// extension endpoint maps it to 429 so the adapter retries with a backoff
// instead of dropping the event.
var ErrBackpressure = errors.New("event sink is at capacity")

type EventSource interface {
	Run(context.Context, EventSink) error
}

type EventType string

const (
	EventMessageCreated  EventType = "message.created"
	EventMessageRecalled EventType = "message.recalled"
	EventAccountStatus   EventType = "account.status"
	EventUnknown         EventType = "unknown"
)

type RecallRequest struct {
	Target  Conversation
	Message MessageRef
	Reason  string
}

type Outbound struct {
	Target      Conversation
	Segments    []Segment
	Mentions    []string
	ReplyTo     *MessageRef
	Passthrough *Passthrough
	// IdempotencyKey lets the adapter de-duplicate a retried command.
	IdempotencyKey string
	// RestoreData is a short-lived adapter-owned quote reference. It must not
	// cross the Hub or be persisted in generic business data.
	RestoreData json.RawMessage
}

// TextOutbound builds the common single-text outbound request.
func TextOutbound(target Conversation, text string) Outbound {
	return Outbound{Target: target, Segments: TextSegments(text)}
}

type Outcome string

const (
	OutcomeSucceeded Outcome = "succeeded"
	OutcomeFailed    Outcome = "failed"
	OutcomeUnknown   Outcome = "unknown"
)

// Receipt reports every platform message the adapter created. A mixed reply
// may become several platform messages; the first one is the primary target
// for quotes and replies.
type Receipt struct {
	Messages []MessageRef
	SentAt   time.Time
	Outcome  Outcome
	// RestoreData is opaque adapter-owned data for later message operations. It
	// is not exposed to callers or included in AI context.
	RestoreData json.RawMessage
}

// Primary returns the first platform message, if the adapter reported one.
func (r Receipt) Primary() (MessageRef, bool) {
	if len(r.Messages) == 0 {
		return MessageRef{}, false
	}
	return r.Messages[0], true
}

type Support string

const (
	Supported   Support = "supported"
	Conditional Support = "conditional"
	Unsupported Support = "unsupported"
)

// Constraints makes "conditional" executable instead of prose. A capability
// without constraints is unconditional; a conditional one must carry at least
// one limit.
type Constraints struct {
	MaxBytes          int64
	MaxDuration       int
	MaxSegments       int
	MaxTargets        int
	ChatTypes         []ChatType
	MediaSources      []MediaSource
	Formats           []string
	RequiresPublicURL bool
	// RequiresPlatformRole is declarative: it tells the operator which platform
	// role the bot needs ("owner", "admin", "owner_or_admin"). The host cannot
	// verify it; the platform still rejects the operation at execution time.
	RequiresPlatformRole string
}

type Capability struct {
	Support     Support
	Reason      string
	Constraints *Constraints
}

// Capabilities are grouped by direction. Mixed content is expressed as ordered
// segments and needs no separate capability: the adapter decides whether to
// render one platform message or split it.
type Capabilities struct {
	Send    SendCapabilities
	Receive ReceiveCapabilities
	Session SessionCapabilities
	Manage  ManageCapabilities
}

type SendCapabilities struct {
	Text        Capability
	Mention     Capability
	Reply       Capability
	Image       Capability
	File        Capability
	Voice       Capability
	Video       Capability
	PassThrough Capability
}

type ReceiveCapabilities struct {
	Text    Capability
	Image   Capability
	File    Capability
	Voice   Capability
	Video   Capability
	Quote   Capability
	Mention Capability
	// VoiceDelivery says how the adapter delivers an inbound voice message:
	// "text" (platform-side transcription) or "file" (original audio in a
	// blob). Empty means "file" so older manifests keep working.
	VoiceDelivery string
}

type SessionCapabilities struct {
	RecallOwn Capability
}

// ManageCapabilities covers group moderation. Platforms differ sharply here:
// WeChat has invite/remove/announce but no mute at all, while QQ-style
// platforms support mute. Every operation is its own capability so an adapter
// declares exactly what it can do instead of a vague "group management yes/no".
type ManageCapabilities struct {
	Invite      Capability
	Remove      Capability
	Mute        Capability
	Unmute      Capability
	MuteAll     Capability
	UnmuteAll   Capability
	Announce    Capability
	SetAdmin    Capability
	RemoveAdmin Capability
	Rename      Capability
	Leave       Capability
	ListMembers Capability
}

// ManageAction is one group moderation operation. The values are stable wire
// names; adapters must not depend on Go identifiers.
type ManageAction string

const (
	ManageInvite      ManageAction = "invite"
	ManageRemove      ManageAction = "remove"
	ManageMute        ManageAction = "mute"
	ManageUnmute      ManageAction = "unmute"
	ManageMuteAll     ManageAction = "mute_all"
	ManageUnmuteAll   ManageAction = "unmute_all"
	ManageAnnounce    ManageAction = "announce"
	ManageSetAdmin    ManageAction = "set_admin"
	ManageRemoveAdmin ManageAction = "remove_admin"
	ManageRename      ManageAction = "rename"
	ManageLeave       ManageAction = "leave"
	ManageListMembers ManageAction = "list_members"
)

// ManageRequest is one platform group operation. The host never interprets
// Members (they are platform IDs); it only validates counts and required
// fields against the declared capability.
type ManageRequest struct {
	Target   Conversation
	Action   ManageAction
	Members  []string
	Text     string
	Duration int
	Reason   string
}

// GroupMember is one platform group member. DisplayName is the in-group alias
// and may be empty.
type GroupMember struct {
	ID          string
	Name        string
	DisplayName string
}

// ManageResult reports what the platform accepted. Affected lists the member
// IDs the operation applied to; Members is filled by list_members.
type ManageResult struct {
	Affected []string
	Members  []GroupMember
}

// Manager is optional, like the recall half of Sender: a channel that can only
// send and receive does not implement it.
type Manager interface {
	Manage(context.Context, ManageRequest) (ManageResult, error)
}
