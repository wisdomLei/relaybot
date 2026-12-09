package pluginruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/quoteref"
	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// hostServices is the complete v1 whitelist. Anything else is unsupported, not
// silently forwarded. The names are part of the manifest contract and live in
// the protocol package; this alias keeps the runtime readable.
var hostServices = protocol.HostServices

// Call implements extserver.Config.Calls. Every service is denied unless the
// plugin declared it in its manifest and an administrator granted it; a plugin
// that still has undecided requests is refused entirely.
func (r *Runtime) Call(ctx context.Context, session extserver.PluginSession, capability string, payload json.RawMessage) (json.RawMessage, error) {
	capability = strings.TrimSpace(capability)
	pluginID := session.ExtensionID()
	if !hostServices[capability] {
		return nil, fmt.Errorf("%w: host service %q", channel.ErrUnsupported, capability)
	}
	dataScope := protocol.ScopeScoped
	sendScope := protocol.ScopeScoped
	if r.store != nil {
		granted, pending, err := r.store.PluginCapabilityState(ctx, pluginID, capability)
		if err != nil {
			return nil, err
		}
		if pending {
			// An open request blocks the whole plugin: the administrator has
			// not finished deciding what it may do.
			_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "permission.denied", capability, "pending")
			return nil, fmt.Errorf("%w: host service %s awaits administrator approval", channel.ErrPermission, capability)
		}
		if !granted {
			_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "permission.denied", capability, "denied")
			return nil, fmt.Errorf("%w: host service %s is not granted", channel.ErrPermission, capability)
		}
		dataScope, sendScope, err = r.store.PluginScopes(ctx, pluginID)
		if err != nil {
			return nil, err
		}
	}

	switch capability {
	case "history.query":
		return r.historyQuery(ctx, pluginID, dataScope, payload)
	case "history.get":
		return r.historyGet(ctx, pluginID, dataScope, payload)
	case "media.read":
		return r.mediaRead(ctx, session, dataScope, payload)
	case "media.put":
		return r.mediaPut(ctx, payload)
	case "message.send":
		return r.messageSend(ctx, pluginID, sendScope, payload)
	case "message.recall":
		return r.messageRecall(ctx, pluginID, sendScope, payload)
	case "tools.list":
		return json.Marshal(map[string]any{"tools": r.ListTools(pluginID)})
	case "tools.call":
		return r.toolsCall(ctx, pluginID, payload)
	case "channels.list":
		return r.channelsList()
	case "capabilities.get":
		return r.capabilitiesGet(payload)
	}
	return nil, fmt.Errorf("%w: host service %q", channel.ErrUnsupported, capability)
}

type historyCursor struct {
	Timestamp time.Time `json:"timestamp"`
	MessageID int64     `json:"messageId"`
}

type historyQuery struct {
	ChannelID      string    `json:"channelId"`
	ConversationID string    `json:"conversationId"`
	MessageID      int64     `json:"messageId"`
	Query          string    `json:"query"`
	After          time.Time `json:"after"`
	Before         time.Time `json:"before"`
	Limit          int       `json:"limit"`
	Order          string    `json:"order"`
	// Cursor is the previous page's nextCursor. Timestamp and messageId are a
	// keyset position and must arrive together.
	Cursor *historyCursor `json:"cursor"`
	// Types matches message_type exactly and ORs the list; SenderIDs matches
	// stored sender ids exactly. Both are optional.
	Types           []string `json:"types"`
	SenderIDs       []string `json:"senderIds"`
	ExcludeRecalled bool     `json:"excludeRecalled"`
	ExcludeSystem   bool     `json:"excludeSystem"`
}

const (
	maxHistoryQueryRunes = 128
	maxHistoryTypes      = 32
	maxHistorySenderIDs  = 64
	maxHistoryLimit      = 2000
	// historyPageBudget caps the serialized page so a media-heavy group does
	// not materialize a multi-megabyte response in the host. A single message
	// over budget is still returned.
	historyPageBudget = 3584 * 1024 // 3.5 MiB
)

func (r *Runtime) historyQuery(ctx context.Context, pluginID, dataScope string, payload json.RawMessage) (json.RawMessage, error) {
	var query historyQuery
	if len(payload) > 0 {
		if err := json.Unmarshal(payload, &query); err != nil {
			return nil, fmt.Errorf("history.query: %w", err)
		}
	}
	channelID := strings.TrimSpace(query.ChannelID)
	if channelID != "" && query.ConversationID != "" && !inScope(channelID, query.ConversationID) {
		return nil, fmt.Errorf("%w: conversation is not in channel %s", channel.ErrPermission, channelID)
	}
	if dataScope == protocol.ScopeAll {
		_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "history.query.cross_scope",
			nonEmptyText(channelID, "*"), "scope_all")
	} else {
		// A scoped plugin may only read a conversation it was granted; a
		// channel-wide or cross-channel scan is refused, never silently
		// narrowed to an empty result.
		if channelID == "" || query.ConversationID == "" {
			return nil, fmt.Errorf("%w: history.query requires channelId and conversationId", channel.ErrPermission)
		}
		allowed, err := r.store.PluginAccessAllows(ctx, pluginID, query.ConversationID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, fmt.Errorf("%w: conversation is not in the plugin access list", channel.ErrPermission)
		}
	}
	if query.MessageID > 0 {
		if channelID == "" {
			return nil, fmt.Errorf("%w: history.query with messageId requires channelId", channel.ErrPermission)
		}
		// A message id is a direct lookup; the other filters only narrow a list
		// and would silently change what the caller asked for.
		message, found, err := r.store.MessageByID(ctx, query.MessageID, channelID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%w: message %d", channel.ErrNotFound, query.MessageID)
		}
		if dataScope != protocol.ScopeAll {
			if allowed, err := r.store.PluginAccessAllows(ctx, pluginID, message.ConversationID); err != nil {
				return nil, err
			} else if !allowed {
				return nil, fmt.Errorf("%w: conversation is not in the plugin access list", channel.ErrPermission)
			}
		}
		return json.Marshal(map[string]any{"messages": []historyMessage{toHistoryMessage(message)}})
	}
	cursor, err := parseHistoryCursor(query.Cursor)
	if err != nil {
		return nil, err
	}
	queryText := strings.TrimSpace(query.Query)
	if utf8.RuneCountInString(queryText) > maxHistoryQueryRunes {
		return nil, fmt.Errorf("%w: history.query query is longer than %d characters",
			channel.ErrInvalid, maxHistoryQueryRunes)
	}
	types, err := normalizeHistoryList(query.Types, maxHistoryTypes, "types")
	if err != nil {
		return nil, err
	}
	senderIDs, err := normalizeHistoryList(query.SenderIDs, maxHistorySenderIDs, "senderIds")
	if err != nil {
		return nil, err
	}
	if channelID != "" {
		for index, id := range senderIDs {
			if !strings.Contains(id, "/") {
				// A plugin may send the bare platform id it sees in a payload;
				// stored sender ids carry the channel prefix.
				senderIDs[index] = channelID + "/" + id
			}
		}
	}
	limit := query.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > maxHistoryLimit {
		limit = maxHistoryLimit
	}
	filter := domain.MessageFilter{
		ChannelID: channelID,
		// The contract promises conversationId is an exact filter, and the
		// scoped access check above is exact too. Without this flag another
		// conversation whose display name contains the requested identity
		// would leak rows the plugin was never granted.
		ConversationID:      query.ConversationID,
		ConversationIDExact: true,
		Query:               queryText,
		Cursor:              cursor,
		Types:               types,
		SenderIDs:           senderIDs,
		ExcludeRecalled:     query.ExcludeRecalled,
		ExcludeSystem:       query.ExcludeSystem,
		From:                query.After,
		To:                  query.Before,
		// One extra row detects a next page without a second query.
		Limit: limit + 1,
	}
	var messages []domain.Message
	if strings.EqualFold(query.Order, "asc") {
		messages, err = r.store.ListMessagesAscending(ctx, filter)
	} else {
		messages, err = r.store.SearchMessages(ctx, filter)
	}
	if err != nil {
		return nil, err
	}
	hasMore := len(messages) > limit
	if hasMore {
		messages = messages[:limit]
	} else if limit == maxHistoryLimit && len(messages) == limit {
		// The store caps a single read at maxHistoryLimit, so the requested
		// limit+1 arrived as exactly limit rows. Probe past the last row to keep
		// hasMore truthful instead of silently ending a maximum-size page.
		last := messages[len(messages)-1]
		probe := filter
		probe.Cursor = &domain.MessageCursor{Timestamp: last.Timestamp, ID: last.ID}
		probe.Limit = 1
		var extra []domain.Message
		if strings.EqualFold(query.Order, "asc") {
			extra, err = r.store.ListMessagesAscending(ctx, probe)
		} else {
			extra, err = r.store.SearchMessages(ctx, probe)
		}
		if err != nil {
			return nil, err
		}
		hasMore = len(extra) > 0
	}
	result := make([]historyMessage, 0, len(messages))
	used := 0
	for _, message := range messages {
		item := toHistoryMessage(message)
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		if len(result) > 0 && used+len(encoded) > historyPageBudget {
			// The page is full by bytes even though rows remain; the cursor
			// lets the caller continue.
			hasMore = true
			break
		}
		used += len(encoded)
		result = append(result, item)
	}
	response := map[string]any{"messages": result, "hasMore": hasMore}
	if hasMore && len(result) > 0 {
		last := result[len(result)-1]
		response["nextCursor"] = historyCursor{Timestamp: last.Timestamp, MessageID: last.MessageID}
	}
	return json.Marshal(response)
}

// normalizeHistoryList trims, drops empty entries, de-duplicates (keeping the
// first position) and enforces the per-field item cap.
func normalizeHistoryList(values []string, max int, field string) ([]string, error) {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, raw := range values {
		value := strings.TrimSpace(raw)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		result = append(result, value)
		if len(result) > max {
			return nil, fmt.Errorf("%w: history.query %s accepts at most %d items",
				channel.ErrInvalid, field, max)
		}
	}
	return result, nil
}

// parseHistoryCursor requires both halves of the keyset position. An empty
// object means "no cursor"; one half alone is an invalid request.
func parseHistoryCursor(cursor *historyCursor) (*domain.MessageCursor, error) {
	if cursor == nil {
		return nil, nil
	}
	hasTime := !cursor.Timestamp.IsZero()
	hasID := cursor.MessageID != 0
	if hasTime != hasID {
		return nil, fmt.Errorf("%w: history.query cursor requires timestamp and messageId together",
			channel.ErrInvalid)
	}
	if !hasTime {
		return nil, nil
	}
	if cursor.MessageID < 0 {
		return nil, fmt.Errorf("%w: history.query cursor.messageId must be positive",
			channel.ErrInvalid)
	}
	return &domain.MessageCursor{Timestamp: cursor.Timestamp, ID: cursor.MessageID}, nil
}

type historyMessage struct {
	MessageID int64 `json:"messageId"`
	// ExternalID is the platform-side message id (for example a WeChat msgid).
	// MessageID is still the host row id; the two are not interchangeable. Rows
	// the host has no platform identity for omit the field.
	ExternalID       string               `json:"externalId,omitempty"`
	ChannelID        string               `json:"channelId"`
	ConversationID   string               `json:"conversationId"`
	ConversationName string               `json:"conversationName,omitempty"`
	ChatType         string               `json:"chatType"`
	Direction        string               `json:"direction"`
	MessageType      string               `json:"messageType"`
	Sender           protocol.Actor       `json:"sender"`
	Mentions         []protocol.Actor     `json:"mentions,omitempty"`
	Body             string               `json:"body"`
	Segments         []protocol.Segment   `json:"segments,omitempty"`
	ReplyTo          *protocol.MessageRef `json:"replyTo,omitempty"`
	Quote            *protocol.Quote      `json:"quote,omitempty"`
	TriggeredPlugin  string               `json:"triggeredPlugin,omitempty"`
	Recalled         bool                 `json:"recalled"`
	RecalledAt       *time.Time           `json:"recalledAt,omitempty"`
	RecalledBy       string               `json:"recalledBy,omitempty"`
	RecallReason     string               `json:"recallReason,omitempty"`
	Timestamp        time.Time            `json:"timestamp"`
}

func toHistoryMessage(message domain.Message) historyMessage {
	item := historyMessage{
		MessageID:        message.ID,
		ExternalID:       message.ExternalID,
		ChannelID:        message.ChannelID,
		ConversationID:   message.ConversationID,
		ConversationName: message.ConversationName,
		ChatType:         message.ChatType,
		Direction:        message.Direction,
		MessageType:      message.MessageType,
		Sender:           protocol.Actor{ChannelID: message.ChannelID, ID: message.SenderID, Name: message.SenderName},
		Body:             message.Body,
		TriggeredPlugin:  message.TriggeredPlugin,
		Recalled:         message.Recalled,
		RecalledBy:       message.RecalledBy,
		RecallReason:     message.RecallReason,
		Timestamp:        message.Timestamp,
	}
	if !message.RecalledAt.IsZero() {
		recalledAt := message.RecalledAt
		item.RecalledAt = &recalledAt
	}
	if message.SegmentsJSON != "" {
		var segments []channel.Segment
		if err := json.Unmarshal([]byte(message.SegmentsJSON), &segments); err == nil {
			item.Segments = protocol.SegmentsToWire(segments)
		}
	}
	if item.Segments == nil && message.Body != "" {
		item.Segments = []protocol.Segment{{Type: "text", Text: message.Body}}
	}
	if message.MentionsJSON != "" {
		var mentions []channel.Actor
		if err := json.Unmarshal([]byte(message.MentionsJSON), &mentions); err == nil {
			for _, mention := range mentions {
				channelID := string(mention.ChannelID)
				if channelID == "" {
					channelID = message.ChannelID
				}
				item.Mentions = append(item.Mentions, protocol.Actor{
					ChannelID: channelID, ID: mention.ID, Name: mention.Name,
				})
			}
		}
	}
	if message.ReplyToID != "" {
		item.ReplyTo = &protocol.MessageRef{ChannelID: message.ChannelID, ID: message.ReplyToID}
	}
	if message.QuoteJSON != "" {
		var quote channel.Quote
		if err := json.Unmarshal([]byte(message.QuoteJSON), &quote); err == nil {
			// Stored quotes already have restore data and inline bytes stripped;
			// converting through the wire type keeps one shape for plugins.
			wire := protocol.QuoteToWire(quote)
			item.Quote = &wire
		}
	}
	if item.Quote == nil && (message.QuoteSender != "" || message.QuoteText != "") {
		// Rows written before quote_json existed only carry the sender id and
		// the quoted text. Keep them readable with the old shape.
		item.Quote = &protocol.Quote{
			Sender: protocol.Actor{ChannelID: message.ChannelID, ID: message.QuoteSender},
			Text:   message.QuoteText,
		}
	}
	return item
}

func (r *Runtime) historyGet(ctx context.Context, pluginID, dataScope string, payload json.RawMessage) (json.RawMessage, error) {
	var request struct {
		ChannelID string `json:"channelId"`
		MessageID int64  `json:"messageId"`
	}
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, fmt.Errorf("history.get: %w", err)
	}
	if request.ChannelID == "" || request.MessageID <= 0 {
		return nil, fmt.Errorf("history.get: channelId and messageId are required")
	}
	message, found, err := r.store.MessageByID(ctx, request.MessageID, request.ChannelID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: message %d", channel.ErrNotFound, request.MessageID)
	}
	if dataScope != protocol.ScopeAll {
		allowed, err := r.store.PluginAccessAllows(ctx, pluginID, message.ConversationID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, fmt.Errorf("%w: conversation is not in the plugin access list", channel.ErrPermission)
		}
	}
	return json.Marshal(toHistoryMessage(message))
}

type blobInfo struct {
	BlobID string `json:"blobId"`
	Name   string `json:"name,omitempty"`
	MIME   string `json:"mime,omitempty"`
	// Encoding is the platform-independent codec (silk/amr/spx/mp3/wav/other)
	// copied from the segment. Plugins should pick a decoder from this instead
	// of trusting the MIME of a download response.
	Encoding string `json:"encoding,omitempty"`
	Size     int64  `json:"size,omitempty"`
	// DownloadURL is a host-relative signed URL valid for a few minutes. It is
	// only issued for message-scoped reads the plugin was authorized for.
	DownloadURL string    `json:"downloadUrl,omitempty"`
	ExpiresAt   time.Time `json:"expiresAt,omitempty"`
	// Origin marks where a media.read by (channelId, messageId) found the blob:
	// "message" for the message's own SegmentsJSON, "quote" for its QuoteJSON
	// (including quote media backfilled via MessageByExternalID). A bare blobId
	// read and media.put do not set it.
	Origin string `json:"origin,omitempty"`
}

func blobInfoFrom(blob channel.Blob) blobInfo {
	return blobInfo{BlobID: blob.ID, Name: blob.Name, MIME: blob.MIME, Size: blob.Size, ExpiresAt: blob.ExpiresAt}
}

// signedDownloadURL builds the host-relative URL a plugin uses to fetch one
// blob. The query carries the authorized conversation and an HMAC over the
// blob, plugin, conversation and expiry; the extension server verifies all
// four before reading bytes.
func (r *Runtime) signedDownloadURL(session extserver.PluginSession, blobID, conversationID string) string {
	if r.blobSigner == nil {
		return ""
	}
	expiry, signature := r.blobSigner.Sign(blobID, session.ExtensionID(), conversationID)
	query := url.Values{}
	query.Set("conversation", conversationID)
	query.Set("exp", strconv.FormatInt(expiry, 10))
	query.Set("sig", signature)
	return "/v1/sessions/" + url.PathEscape(session.SessionID()) +
		"/blobs/" + url.PathEscape(blobID) + "?" + query.Encode()
}

func (r *Runtime) mediaRead(ctx context.Context, session extserver.PluginSession, dataScope string, payload json.RawMessage) (json.RawMessage, error) {
	pluginID := session.ExtensionID()
	var request struct {
		ChannelID string `json:"channelId"`
		MessageID int64  `json:"messageId"`
		BlobID    string `json:"blobId"`
	}
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, fmt.Errorf("media.read: %w", err)
	}
	if r.blobs == nil {
		return nil, fmt.Errorf("%w: media store is not configured", channel.ErrUnavailable)
	}
	if request.BlobID != "" {
		blob, err := r.blobs.Stat(request.BlobID)
		if err != nil {
			return nil, err
		}
		// A bare blob ID has no conversation to authorize, so this branch can
		// never yield a download reference. Callers that need bytes ask by
		// (channelId, messageId), where the host can check the access list and
		// sign a short-lived URL.
		return json.Marshal(map[string]any{"blobs": []blobInfo{blobInfoFrom(blob)}})
	}
	if request.MessageID <= 0 || request.ChannelID == "" {
		return nil, fmt.Errorf("media.read: channelId and messageId or blobId are required")
	}
	message, found, err := r.store.MessageByID(ctx, request.MessageID, request.ChannelID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: message %d", channel.ErrNotFound, request.MessageID)
	}
	if dataScope != protocol.ScopeAll {
		allowed, err := r.store.PluginAccessAllows(ctx, pluginID, message.ConversationID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, fmt.Errorf("%w: conversation is not in the plugin access list", channel.ErrPermission)
		}
	}
	var segments []channel.Segment
	if message.SegmentsJSON != "" {
		_ = json.Unmarshal([]byte(message.SegmentsJSON), &segments)
	}
	seen := make(map[string]bool)
	result := make([]blobInfo, 0, len(segments))
	appendBlob := func(segment channel.Segment, origin string) {
		if segment.Media == nil || segment.Media.Source != channel.MediaSourceBlob || segment.Media.BlobID == "" {
			return
		}
		if seen[segment.Media.BlobID] {
			return
		}
		seen[segment.Media.BlobID] = true
		blob, err := r.blobs.Stat(segment.Media.BlobID)
		if err != nil {
			return
		}
		info := blobInfoFrom(blob)
		info.Encoding = string(segment.Media.Encoding)
		info.Origin = origin
		// Sign with the conversation this read was authorized against, never the
		// quote's external Ref.ChannelID.
		info.DownloadURL = r.signedDownloadURL(session, blob.ID, message.ConversationID)
		result = append(result, info)
	}
	for _, segment := range segments {
		appendBlob(segment, "message")
	}
	// A quoted message's media lives in QuoteJSON, not SegmentsJSON. Sign those
	// blobs too under the same message/conversation authorization, deduplicating
	// against the message's own segments.
	if message.QuoteJSON != "" {
		var quote channel.Quote
		if err := json.Unmarshal([]byte(message.QuoteJSON), &quote); err == nil {
			// Rows written before the host backfilled quote media only carry the
			// adapter's text preview, but the original message is usually stored
			// with a permanent blob. Complete the quote from that row so existing
			// replies become readable without waiting for the adapter to resend
			// them. Only a message in the authorized conversation may supply the
			// media: a quote reference must never sign a foreign conversation's
			// blob.
			segments, resolveErr := quoteref.Resolve(ctx, r.store.MessageByExternalID,
				message.ChannelID, &quote, func(source domain.Message) bool {
					return source.ConversationID == message.ConversationID
				})
			if resolveErr != nil {
				segments = quote.Segments
			}
			// The message's own segments are walked first, so a blob present in
			// both the body and the quote appears once and is marked "message":
			// the body takes precedence.
			for _, segment := range segments {
				appendBlob(segment, "quote")
			}
		}
	}
	return json.Marshal(map[string]any{"blobs": result})
}

func (r *Runtime) mediaPut(ctx context.Context, payload json.RawMessage) (json.RawMessage, error) {
	var request struct {
		BlobID string `json:"blobId"`
	}
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, fmt.Errorf("media.put: %w", err)
	}
	if request.BlobID == "" {
		return nil, fmt.Errorf("media.put: blobId is required")
	}
	if r.blobs == nil {
		return nil, fmt.Errorf("%w: media store is not configured", channel.ErrUnavailable)
	}
	blob, err := r.blobs.Promote(ctx, request.BlobID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(blobInfoFrom(blob))
}

func (r *Runtime) messageSend(ctx context.Context, pluginID, sendScope string, payload json.RawMessage) (json.RawMessage, error) {
	var wire protocol.Outbound
	if err := json.Unmarshal(payload, &wire); err != nil {
		return nil, fmt.Errorf("message.send: %w", err)
	}
	outbound, err := protocol.OutboundFromWire(wire)
	if err != nil {
		return nil, err
	}
	if outbound.Target.ChannelID == "" {
		return nil, fmt.Errorf("message.send: target.channelId is required")
	}
	target := outbound.Target
	if sendScope != protocol.ScopeAll {
		if target.ID == "" {
			return nil, fmt.Errorf("message.send: target.id is required")
		}
		allowed, err := r.store.PluginAccessAllows(ctx, pluginID, target.ID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, fmt.Errorf("%w: target conversation is not in the plugin access list", channel.ErrPermission)
		}
	} else {
		_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "message.send.cross_scope",
			fmt.Sprintf("%s/%s", target.ChannelID, target.ID), "scope_all")
	}
	unscopeOutbound(outbound.Target.ChannelID, &outbound)
	receipt, err := r.hub.Send(ctx, outbound.Target.ChannelID, outbound)
	if err != nil {
		return nil, err
	}
	r.persistReceipt(ctx, target, outbound, receipt)
	_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "message.send", target.ID, "")
	return json.Marshal(protocol.ReceiptToWire(receipt))
}

// messageRecall asks the adapter to withdraw one message the bot sent earlier.
// Only outbound rows are eligible: the host never lets a plugin recall somebody
// else's message. Adapter-owned RestoreData is looked up from the stored receipt
// and passed back unchanged; it is never returned to the plugin.
func (r *Runtime) messageRecall(ctx context.Context, pluginID, sendScope string, payload json.RawMessage) (json.RawMessage, error) {
	var request struct {
		ChannelID string `json:"channelId"`
		MessageID int64  `json:"messageId"`
		Reason    string `json:"reason,omitempty"`
	}
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, fmt.Errorf("message.recall: %w", err)
	}
	request.ChannelID = strings.TrimSpace(request.ChannelID)
	if request.ChannelID == "" || request.MessageID <= 0 {
		return nil, fmt.Errorf("message.recall: channelId and messageId are required")
	}
	message, found, err := r.store.MessageByID(ctx, request.MessageID, request.ChannelID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("%w: message %d", channel.ErrNotFound, request.MessageID)
	}
	if message.Direction != domain.DirectionOutbound {
		return nil, fmt.Errorf("%w: only outbound messages can be recalled", channel.ErrPermission)
	}
	if sendScope != protocol.ScopeAll {
		allowed, err := r.store.PluginAccessAllows(ctx, pluginID, message.ConversationID)
		if err != nil {
			return nil, err
		}
		if !allowed {
			return nil, fmt.Errorf("%w: conversation is not in the plugin access list", channel.ErrPermission)
		}
	} else {
		_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "message.recall.cross_scope",
			fmt.Sprintf("%s/%d", request.ChannelID, request.MessageID), "scope_all")
	}
	externalID := strings.TrimSpace(message.ExternalID)
	if externalID == "" {
		return nil, fmt.Errorf("%w: message %d has no platform identity", channel.ErrUnsupported, request.MessageID)
	}
	channelID := channel.ChannelID(request.ChannelID)
	recall := channel.RecallRequest{
		Target: channel.Conversation{
			ChannelID: channelID,
			ID:        unscopeIdentity(channelID, message.ConversationID),
			ChatType:  channel.ChatType(message.ChatType),
			Name:      message.ConversationName,
		},
		Message: channel.MessageRef{
			ChannelID: channelID,
			ID:        externalID,
		},
		Reason: request.Reason,
	}
	if json.Valid([]byte(message.RestoreData)) && message.RestoreData != "" {
		recall.Message.RestoreData = json.RawMessage(message.RestoreData)
	}
	err = r.hub.Recall(ctx, channelID, recall)
	status := "ok"
	if err != nil {
		status = "error"
	}
	_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "message.recall",
		fmt.Sprintf("%s/%d", request.ChannelID, request.MessageID), status)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"recalled": true})
}

// unscopeIdentity is the inverse of the engine's channel scoping: adapters
// always receive their native conversation id.
func unscopeIdentity(id channel.ChannelID, identity string) string {
	prefix := string(id) + "/"
	if strings.HasPrefix(identity, prefix) {
		return strings.TrimPrefix(identity, prefix)
	}
	return identity
}

const (
	// crossCallsPerMinute bounds one caller/callee pair. The limit counts calls
	// that passed the grant check; a denied call never reaches the callee.
	crossCallsPerMinute = 120
	crossCallWindow     = time.Minute
	// maxToolResultBytes caps what a plugin receives from another plugin's
	// tool. A larger result is truncated and audited, never silently accepted.
	maxToolResultBytes = 1 << 20
	maxToolViaRunes    = 64
)

// toolCallResponse is the tools.call result shape returned to the caller.
type toolCallResponse struct {
	Content    []protocol.Segment `json:"content,omitempty"`
	Structured json.RawMessage    `json:"structured,omitempty"`
	Truncated  bool               `json:"truncated,omitempty"`
}

func (r *Runtime) toolsCall(ctx context.Context, pluginID string, payload json.RawMessage) (json.RawMessage, error) {
	var request struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		// Via is the caller's own description of where the call came from
		// (for example "page:board"). It is recorded as a claim, never trusted.
		Via string `json:"via"`
	}
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, fmt.Errorf("tools.call: %w", err)
	}
	name := strings.TrimSpace(request.Name)
	if name == "" {
		return nil, fmt.Errorf("tools.call: name is required")
	}
	callee, toolName := r.splitQualified(name)
	if callee == "" || toolName == "" {
		return nil, fmt.Errorf("%w: tool name must be <plugin>.<tool>", channel.ErrUnsupported)
	}
	if callee == pluginID {
		return nil, fmt.Errorf("%w: a plugin cannot call its own tool", channel.ErrPermission)
	}
	via := normalizeVia(request.Via)
	target := callee + "." + toolName
	r.mu.RLock()
	crossDeny := r.crossPluginDeny
	r.mu.RUnlock()
	if crossDeny && r.store != nil {
		granted, err := r.store.PluginToolGranted(ctx, pluginID, callee, toolName)
		if err != nil {
			return nil, err
		}
		if !granted {
			_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "tool.call", target,
				"target="+target+" status=denied reason=no-grant via="+via)
			return nil, fmt.Errorf("%w: calling another plugin's tools requires administrator approval",
				channel.ErrPermission)
		}
	}
	if !r.allowCrossCall(pluginID, callee) {
		_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "tool.call", target,
			"target="+target+" status=denied reason=rate-limited via="+via)
		return nil, fmt.Errorf("%w: at most %d calls per minute to %s",
			channel.ErrRateLimited, crossCallsPerMinute, callee)
	}
	result, descriptor, err := r.invokeTool(ctx, callee, toolName, request.Arguments)
	resultStatus := "ok"
	if err != nil {
		resultStatus = "error"
	}
	_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "tool.call", target,
		"target="+target+" status=granted result="+resultStatus+" via="+via+
			" schema="+string(descriptor.InputSchema))
	if err != nil {
		return nil, err
	}
	response, marshalErr := json.Marshal(toolCallResponse{
		Content: result.Content, Structured: result.Structured,
	})
	if marshalErr != nil {
		return nil, marshalErr
	}
	if len(response) <= maxToolResultBytes {
		return response, nil
	}
	_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "tool.result.truncated", target,
		fmt.Sprintf("target=%s status=granted via=%s bytes=%d limit=%d",
			target, via, len(response), maxToolResultBytes))
	return truncateToolResponse(result), nil
}

// allowCrossCall records one granted cross-plugin call and reports whether the
// (caller, callee) pair is still under its per-minute limit.
func (r *Runtime) allowCrossCall(caller, callee string) bool {
	now := r.now()
	key := caller + "\x00" + callee
	r.limitMu.Lock()
	defer r.limitMu.Unlock()
	window := r.crossCalls[key]
	cutoff := now.Add(-crossCallWindow)
	kept := window[:0]
	for _, stamp := range window {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	if len(kept) >= crossCallsPerMinute {
		r.crossCalls[key] = kept
		return false
	}
	r.crossCalls[key] = append(kept, now)
	return true
}

// SetCrossPluginDeny turns the stage-2 default deny on or off. Turning it off
// restores the old behavior where any approved tools.call may reach any
// plugin's tool; grants stay in the database and apply again when re-enabled.
func (r *Runtime) SetCrossPluginDeny(enabled bool) {
	r.mu.Lock()
	r.crossPluginDeny = enabled
	r.mu.Unlock()
}

// normalizeVia keeps the caller's self-reported origin readable in audit rows
// without letting it inject control characters or unbounded text.
func normalizeVia(value string) string {
	value = strings.TrimSpace(value)
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, value)
	runes := []rune(value)
	if len(runes) > maxToolViaRunes {
		value = string(runes[:maxToolViaRunes]) + "…"
	}
	if value == "" {
		return "-"
	}
	return value
}

// truncateToolResponse builds a response that fits the 1 MiB budget. It keeps
// as much of the leading text content as fits, drops structured data, and marks
// the result truncated.
func truncateToolResponse(result protocol.ToolResult) json.RawMessage {
	limit := maxToolResultBytes - 512
	kept := make([]protocol.Segment, 0, len(result.Content))
	for _, segment := range result.Content {
		candidate := segment
		for {
			response := toolCallResponse{Content: append(kept, candidate), Truncated: true}
			raw, err := json.Marshal(response)
			if err == nil && len(raw) <= limit {
				kept = append(kept, candidate)
				break
			}
			if candidate.Type != "text" || candidate.Text == "" {
				candidate = protocol.Segment{}
				break
			}
			runes := []rune(candidate.Text)
			if len(runes) <= 1 {
				candidate = protocol.Segment{}
				break
			}
			candidate.Text = string(runes[:len(runes)/2])
		}
		if candidate.Type == "" {
			break
		}
	}
	response, err := json.Marshal(toolCallResponse{Content: kept, Truncated: true})
	if err != nil || len(response) > maxToolResultBytes {
		return json.RawMessage(`{"truncated":true}`)
	}
	return response
}

type channelInfo struct {
	ChannelID string           `json:"channelId"`
	Account   protocol.Account `json:"account"`
	State     string           `json:"state,omitempty"`
	Reason    string           `json:"reason,omitempty"`
	Since     time.Time        `json:"since,omitempty"`
}

func (r *Runtime) channelsList() (json.RawMessage, error) {
	ids := r.hub.IDs()
	result := make([]channelInfo, 0, len(ids))
	for _, id := range ids {
		info := channelInfo{ChannelID: string(id)}
		var status channelstatus.Status
		if r.status != nil {
			if value, ok := r.status.Get(id); ok {
				status = value
			}
		}
		account := status.Account
		if account.ID == "" && r.status != nil {
			account, _ = r.status.Account(id)
		}
		info.Account = protocol.Account{ID: account.ID, Name: account.Name, Online: account.Online}
		info.State = string(status.State)
		info.Reason = status.Reason
		info.Since = status.Since
		result = append(result, info)
	}
	return json.Marshal(map[string]any{"channels": result})
}

func (r *Runtime) capabilitiesGet(payload json.RawMessage) (json.RawMessage, error) {
	var request struct {
		ChannelID string `json:"channelId"`
	}
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, fmt.Errorf("capabilities.get: %w", err)
	}
	if request.ChannelID == "" {
		return nil, fmt.Errorf("capabilities.get: channelId is required")
	}
	sender, ok := r.hub.Lookup(channel.ChannelID(request.ChannelID))
	if !ok {
		return nil, fmt.Errorf("%w: channel %q", channel.ErrNotFound, request.ChannelID)
	}
	return json.Marshal(protocol.CapabilitiesFromChannel(sender.Capabilities()))
}

func inScope(channelID, identity string) bool {
	return identity == channelID || strings.HasPrefix(identity, channelID+"/")
}

func nonEmptyText(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
