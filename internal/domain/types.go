package domain

import (
	"encoding/json"
	"strings"
	"time"

	"relaybot/internal/pluginabi"
)

const (
	ChatPrivate = "private"
	ChatGroup   = "group"

	DirectionInbound  = "inbound"
	DirectionOutbound = "outbound"

	CapabilityKeyword = "relaybot.keyword.invoke.v1"
	CapabilityAI      = "relaybot.ai.decide.v1"
	// CapabilityMemoryDigest marks an AI plugin that understands the two-stage
	// daily memory protocol: atomic facts first, then per-subject consolidation.
	// An older plugin keeps the one-call protocol and the host falls back to it.
	CapabilityMemoryDigest = "relaybot.memory.digest.v1"
	// CapabilityAdmin is the generic control-panel capability. A plugin that
	// declares it can render its own console page data for administrators.
	CapabilityAdmin = "relaybot.plugin.admin.v1"

	// Mention policy values for plugin_group_policies.mention.
	// inherit: follow the conversation's no_mention flag.
	// require: keywords need an @bot even when the conversation allows no-mention.
	// never:   keywords work without an @bot.
	MentionInherit = "inherit"
	MentionRequire = "require"
	MentionNever   = "never"
)

// NormalizeMention clamps an unset or unknown mention policy to inherit.
func NormalizeMention(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case MentionRequire:
		return MentionRequire
	case MentionNever:
		return MentionNever
	default:
		return MentionInherit
	}
}

// PluginGroupPolicy is one per-group override of a plugin's routing policy.
// GroupID "" is the plugin-wide default. A group row only overrides the fields
// it explicitly sets: EnabledSet=false follows the global switch, and
// Mention=inherit follows the global wake policy. A missing row means "follow
// the plugin-wide default", which is the pre-policy behaviour for an upgraded
// host that has no configuration yet.
type PluginGroupPolicy struct {
	PluginID   string `json:"plugin_id"`
	GroupID    string `json:"group_id"`
	Enabled    bool   `json:"enabled"`
	EnabledSet bool   `json:"enabled_set"`
	Mention    string `json:"mention"`
}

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
	ReplyToID        string
	Timestamp        time.Time
	Mentioned        bool
	QuotedBot        bool
	QuoteSender      string
	QuoteText        string
	SendResult       string
	Ignored          bool
	IgnoreReason     string
	CreatedAt        time.Time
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
	ID        string `json:"id"`
	ChatType  string `json:"chat_type"`
	Title     string `json:"title,omitempty"`
	NoMention bool   `json:"no_mention"`
}

type MessageView struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Timestamp time.Time       `json:"timestamp"`
	Raw       json.RawMessage `json:"raw,omitempty"`
}

type KeywordRequest struct {
	Version      string           `json:"version"`
	TraceID      string           `json:"trace_id"`
	PluginID     string           `json:"plugin_id"`
	Keyword      string           `json:"keyword"`
	Arguments    string           `json:"arguments"`
	Conversation Conversation     `json:"conversation"`
	Sender       Sender           `json:"sender"`
	Message      MessageView      `json:"message"`
	Context      []ContextMessage `json:"context"`
}

type Decision struct {
	Action   string      `json:"action"`
	Text     string      `json:"text,omitempty"`
	Mentions []string    `json:"mentions,omitempty"`
	Parts    []ReplyPart `json:"parts,omitempty"`
	// Quote asks the host to send the reply as a quote of the triggering
	// message instead of a plain text message.
	Quote bool `json:"quote,omitempty"`
}

type ReplyPart struct {
	// Type is one of text, image, file, video, voice, emoji, link, card,
	// position, pat, music, app, forward, revoke.
	Type string `json:"type"`
	Text string `json:"text,omitempty"`
	URL  string `json:"url,omitempty"`
	Name string `json:"name,omitempty"`
	// ThumbURL is the cover image for video/link/music cards.
	ThumbURL string `json:"thumb_url,omitempty"`
	Duration int    `json:"duration,omitempty"`
	Format   string `json:"format,omitempty"`
	MD5      string `json:"md5,omitempty"`
	Title    string `json:"title,omitempty"`
	Desc     string `json:"desc,omitempty"`
	// Username/Nickname/Alias describe a shared contact card.
	Username string  `json:"username,omitempty"`
	Nickname string  `json:"nickname,omitempty"`
	Alias    string  `json:"alias,omitempty"`
	Lat      float64 `json:"lat,omitempty"`
	Lon      float64 `json:"lon,omitempty"`
	Label    string  `json:"label,omitempty"`
	POIName  string  `json:"poi_name,omitempty"`
	Scale    int     `json:"scale,omitempty"`
	// Pat is the wxid patted by a "pat" part.
	Pat     string `json:"pat,omitempty"`
	AppType int    `json:"app_type,omitempty"`
	XML     string `json:"xml,omitempty"`
	// ForwardType is the forwarded media kind (image/video/file).
	ForwardType string `json:"forward_type,omitempty"`
	ExtendXML   string `json:"extend_xml,omitempty"`
	// ClientID/NewID/CreateTime identify the message recalled by "revoke".
	ClientID   int64  `json:"client_id,omitempty"`
	NewID      uint64 `json:"new_id,omitempty"`
	CreateTime int64  `json:"create_time,omitempty"`
	AlbumURL   string `json:"album_url,omitempty"`
	Mid        string `json:"mid,omitempty"`
	Lyric      string `json:"lyric,omitempty"`
	DataURL    string `json:"data_url,omitempty"`
}

// AdminRequest is the payload for the generic admin capability. Actions are
// plugin-defined; the web panel only understands the shared browse surface.
type AdminRequest struct {
	Version string   `json:"version"`
	Action  string   `json:"action"`
	Scope   string   `json:"scope,omitempty"`
	ID      string   `json:"id,omitempty"`
	IDs     []string `json:"ids,omitempty"`
	Tag     string   `json:"tag,omitempty"`
	Tags    []string `json:"tags,omitempty"`
	Status  string   `json:"status,omitempty"`
	Limit   int      `json:"limit,omitempty"`
	Offset  int      `json:"offset,omitempty"`
	Actor   string   `json:"actor,omitempty"`
	// Query carries the raw console query string when a plugin renders its own
	// workbench (action "ui"). The host caps it at 4 KiB.
	Query string `json:"query,omitempty"`
}

// AdminScope summarises one conversation bucket in a plugin console.
type AdminScope struct {
	ID       string `json:"id"`
	ChatType string `json:"chat_type,omitempty"`
	Title    string `json:"title,omitempty"`
	Approved int    `json:"approved"`
	Pending  int    `json:"pending"`
}

// AdminEntryView is one console row.
type AdminEntryView struct {
	ID         string    `json:"id"`
	Scope      string    `json:"scope"`
	ChatType   string    `json:"chat_type,omitempty"`
	ScopeTitle string    `json:"scope_title,omitempty"`
	Tags       []string  `json:"tags,omitempty"`
	Status     string    `json:"status"`
	Text       string    `json:"text,omitempty"`
	SenderID   string    `json:"sender_id,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	ImageType  string    `json:"image_type,omitempty"`
	Asset      string    `json:"asset,omitempty"`
	Thumb      string    `json:"thumb,omitempty"`
	DecidedAt  time.Time `json:"decided_at,omitzero"`
	DecidedBy  string    `json:"decided_by,omitempty"`
	UpdatedAt  time.Time `json:"updated_at,omitzero"`
	UpdatedBy  string    `json:"updated_by,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// AdminTag is one tag and how many live entries carry it.
type AdminTag struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// AdminResponse is the plugin's answer to an AdminRequest.
type AdminResponse struct {
	OK      bool             `json:"ok"`
	Error   string           `json:"error,omitempty"`
	Message string           `json:"message,omitempty"`
	Scopes  []AdminScope     `json:"scopes,omitempty"`
	Entries []AdminEntryView `json:"entries,omitempty"`
	Total   int              `json:"total,omitempty"`
	Tags    []AdminTag       `json:"tags,omitempty"`
	Changed int              `json:"changed,omitempty"`
	Skipped int              `json:"skipped,omitempty"`
	// HTML is an HTML body fragment returned by a plugin that renders its own
	// console (action "ui"). The host sandboxes it inside an iframe; it must be
	// smaller than 200 KiB.
	HTML string `json:"html,omitempty"`
}

type CommandSpec struct {
	Root       string
	Aliases    []string
	Scope      pluginabi.Scope
	SchemaJSON string
	Path       []CommandStep
}

type CommandStep struct {
	Name    string
	Aliases []string
	Scope   pluginabi.Scope
}

func CommandsFromSchema(schema pluginabi.Schema) []CommandSpec {
	var result []CommandSpec
	var walk func([]pluginabi.Node, []CommandStep)
	walk = func(nodes []pluginabi.Node, parents []CommandStep) {
		for _, node := range nodes {
			step := CommandStep{Name: node.Name, Aliases: append([]string(nil), node.Aliases...), Scope: node.Scope}
			path := append(append([]CommandStep(nil), parents...), step)
			encoded, _ := json.Marshal(node)
			root := path[0]
			owner := false
			for _, entry := range path {
				owner = owner || entry.Scope == pluginabi.ScopeOwner
			}
			scope := pluginabi.ScopeUser
			if owner {
				scope = pluginabi.ScopeOwner
			}
			result = append(result, CommandSpec{
				Root: root.Name, Aliases: append([]string(nil), root.Aliases...), Scope: scope,
				SchemaJSON: string(encoded), Path: path,
			})
			walk(node.Children, path)
		}
	}
	walk(schema.Roots, nil)
	return result
}

type KeywordSpec struct {
	ID      int64
	Keyword string
	Alias   string
}

type PluginSpec struct {
	ID           string
	Name         string
	SortOrder    int
	Keywords     []KeywordSpec
	Commands     []CommandSpec
	ToolGroups   []ToolGroup
	Capabilities map[string]bool
	AIReady      bool
}

func (p PluginSpec) Supports(capability string) bool {
	return p.Capabilities[strings.ToLower(strings.TrimSpace(capability))]
}

type Plugin struct {
	ID             string
	Name           string
	Description    string
	Author         string
	Version        string
	InstallDir     string
	Executable     string
	SHA256         string
	ManifestJSON   string
	DescriptorJSON string
	Enabled        bool
	Builtin        bool
	// System marks a host-required plugin: it may be updated through an
	// uploaded override (with rollback), but it cannot be disabled globally,
	// reset to its builtin copy, or uninstalled.
	System         bool
	SortOrder      int
	TimeoutSeconds int
	Concurrency    int
	Status         string
	LastError      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type PluginVersion struct {
	ID           int64
	PluginID     string
	Version      string
	InstallDir   string
	Executable   string
	SHA256       string
	ManifestJSON string
	Active       bool
	InstalledAt  time.Time
}

// ValidPluginID applies the identifier rules shared by the host, the SDK
// runtime and uploaded plugin bundles.
func ValidPluginID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		character := id[i]
		if character != '_' && character != '-' &&
			(character < 'a' || character > 'z') &&
			(character < 'A' || character > 'Z') &&
			(character < '0' || character > '9') {
			return false
		}
	}
	return true
}

type PluginManifest struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Description  string            `json:"description"`
	Author       string            `json:"author"`
	Executable   string            `json:"executable"`
	SHA256       string            `json:"sha256"`
	Capabilities []string          `json:"capabilities"`
	MinHost      string            `json:"min_host,omitempty"`
	Keywords     []ManifestKeyword `json:"keywords,omitempty"`
	Console      *PluginConsole    `json:"console,omitempty"`
	// System declares a plugin the host depends on. Only builtin manifests may
	// set it, and an uploaded override must keep it.
	System bool `json:"system,omitempty"`
	// ToolGroups tells the AI which commands belong together and when to load
	// them. It is optional; plugins without it get one default group.
	ToolGroups []ToolGroup `json:"tool_groups,omitempty"`
}

// ToolGroup is a discoverable bundle of plugin commands. Commands are paths of
// command-node names, e.g. ["archive", "list"].
type ToolGroup struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	When        string     `json:"when,omitempty"`
	Keywords    []string   `json:"keywords,omitempty"`
	Commands    [][]string `json:"commands,omitempty"`
}

// PluginConsole declares that a plugin renders its own admin workbench. The
// host embeds the HTML fragment returned by the plugin's "ui" admin action in a
// sandboxed iframe and forwards actions through the console RPC bridge.
type PluginConsole struct {
	Mode  string `json:"mode"`            // currently only "html"
	Title string `json:"title,omitempty"` // optional workbench title
}

type ManifestKeyword struct {
	Keyword string   `json:"keyword"`
	Aliases []string `json:"aliases,omitempty"`
}

type MessageFilter struct {
	ChannelID      string
	ConversationID string
	SenderID       string
	Query          string
	From           time.Time
	To             time.Time
	Limit          int
	Offset         int
}

type Stats struct {
	TotalMessages int64
	Inbound       int64
	Outbound      int64
	Ignored       int64
	Conversations int64
	Contacts      int64
	PluginCalls   int64
}

type ACLRule struct {
	ID       int64
	PluginID string
	Effect   string
	Scope    string
	GroupID  string
	Subject  string
	Created  time.Time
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
