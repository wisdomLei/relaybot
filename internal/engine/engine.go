// Package engine consumes channel events and persists every message. Routing
// and replies belong to a future extension layer; this engine only owns ingest,
// media promotion, identity scoping and account state.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/channelhub"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/process"
	"github.com/wisdomLei/relaybot/internal/quoteref"
	"github.com/wisdomLei/relaybot/internal/store"
)

// AccountProvider is the adapter surface the engine needs: the logged-in bot
// identity used for mention matching and outbound attribution.
type AccountProvider interface {
	Account(ctx context.Context) (channel.Account, error)
}

// NameEnqueuer is implemented by the background name resolver. Enqueue calls
// are non-blocking; the resolver owns all rate limiting.
type NameEnqueuer interface {
	EnqueueGroup(groupID string, manual bool) bool
	EnqueueContact(username string, manual bool) bool
}

// Go: Engine 的字段几乎都是接口而不是具体类型。构造函数只要满足接口就能
// 工作，测试里 fakeRunner/fakeSender 因此不需要起进程或连数据库以外的服务。
// 依赖方向是 engine → channel/channelhub 的接口，适配器反过来实现它们。
type Engine struct {
	cfg            config.Config
	store          *store.Store
	hub            *channelhub.Hub
	events         channel.EventSource
	accounts       map[channel.ChannelID]AccountProvider
	defaultAccount AccountProvider
	status         *channelstatus.Registry
	triggers       *dispatch.Table
	deliver        func(context.Context, dispatch.Delivery)
	deliverRecall  func(context.Context, dispatch.RecallDelivery)
	botCommand     func(context.Context, dispatch.BotCommand)
	recallMu       sync.Mutex
	pendingRecalls map[string]pendingRecall
	routingMu      sync.RWMutex
	routing        map[string]string
	routingAt      time.Time
	names          NameEnqueuer
	nameResolvers  map[channel.ChannelID]NameEnqueuer
	blobs          channel.BlobStore
	sequence       *sequencer
	logger         *slog.Logger
}

func New(cfg config.Config, st *store.Store, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	order := &Engine{
		cfg: cfg, store: st,
		logger:         logger.With("component", "engine"),
		accounts:       make(map[channel.ChannelID]AccountProvider),
		nameResolvers:  make(map[channel.ChannelID]NameEnqueuer),
		pendingRecalls: make(map[string]pendingRecall),
	}
	order.sequence = newSequencer(order.processEvent)
	// Load resolves the window from config/env (default 200ms, cap 500ms). A
	// Config built by hand with a zero window flushes immediately, which keeps
	// tests fast; deployments always go through config.Load.
	order.sequence.setWindow(cfg.SequenceWindow)
	return order
}

// SetSequenceWindow changes how long sequenced events are held before they are
// flushed in order. It is clamped to [0, 500ms]; zero flushes immediately.
func (e *Engine) SetSequenceWindow(window time.Duration) {
	if e.sequence != nil {
		e.sequence.setWindow(window)
	}
}

// SetNameResolver attaches the background name resolver as the fallback for
// channels that do not have a channel-specific resolver. It is optional.
func (e *Engine) SetNameResolver(resolver NameEnqueuer) {
	e.names = resolver
}

// SetChannelNameResolver scopes a name resolver to one channel. A WeChat name
// resolver must never be asked to resolve QQ group ids, so multi-channel hosts
// should register one per channel instead of using the global fallback.
func (e *Engine) SetChannelNameResolver(id channel.ChannelID, resolver NameEnqueuer) {
	if resolver == nil {
		delete(e.nameResolvers, id)
		return
	}
	e.nameResolvers[id] = resolver
}

func (e *Engine) nameResolverFor(id channel.ChannelID) NameEnqueuer {
	if resolver := e.nameResolvers[id]; resolver != nil {
		return resolver
	}
	return e.names
}

// SetChannelHub enables the generic send path. The channel is taken from each
// inbound event, so one hub serves every registered adapter.
func (e *Engine) SetChannelHub(hub *channelhub.Hub) {
	e.hub = hub
}

// scopedIdentity namespaces host-owned identities so two platforms can both
// have group "123456" without merging their history, ACL, roles or plugin
// state. The operation is idempotent and applies to every channel.
func scopedIdentity(id channel.ChannelID, external string) string {
	if external == "" || id == "" {
		return external
	}
	prefix := string(id) + "/"
	if strings.HasPrefix(external, prefix) {
		return external
	}
	return prefix + external
}

// scopeInbound converts the adapter's native identity into channel-scoped
// identity for everything the host owns. Outbound sends still use the Wire*
// fields, which keep the ids the adapter must use on the wire.
func (e *Engine) scopeInbound(in *Inbound) {
	if in.scoped {
		return
	}
	in.scoped = true
	in.WireRoomID = in.RoomID
	in.WireSenderID = in.SenderID
	in.WireReceiverID = in.ReceiverID
	in.WireMentions = make([]string, 0, len(in.Mentions))
	for _, mention := range in.Mentions {
		in.WireMentions = append(in.WireMentions, mention.ID)
	}
	if in.ChannelID == "" {
		return
	}
	in.RoomID = scopedIdentity(in.ChannelID, in.RoomID)
	in.SenderID = scopedIdentity(in.ChannelID, in.SenderID)
	in.ReceiverID = scopedIdentity(in.ChannelID, in.ReceiverID)
	for index := range in.Mentions {
		in.Mentions[index].ChannelID = in.ChannelID
		in.Mentions[index].ID = scopedIdentity(in.ChannelID, in.Mentions[index].ID)
	}
	if in.ReplyTo != nil {
		in.ReplyTo.ChannelID = in.ChannelID
		in.ReplyTo.ID = scopedIdentity(in.ChannelID, in.ReplyTo.ID)
	}
	if in.Quote != nil {
		in.Quote.Ref.ChannelID = in.ChannelID
		in.Quote.Ref.ID = scopedIdentity(in.ChannelID, in.Quote.Ref.ID)
		in.Quote.Sender.ChannelID = in.ChannelID
		in.Quote.Sender.ID = scopedIdentity(in.ChannelID, in.Quote.Sender.ID)
	}
}

// SetEventSource attaches the channel that feeds inbound messages. Run needs
// one; the engine has no platform fallback of its own.
func (e *Engine) SetEventSource(source channel.EventSource) {
	e.events = source
}

// Go: 这是可重连的主循环。ctx.Err() 非 nil 表示整个进程在退出；事件源返回
// ErrUnavailable（进程在但没登录）时固定等 10 秒，其他错误走指数退避。
// sleep 返回 false 说明 ctx 在等待期间被取消，循环直接退出，不再重试。
func (e *Engine) Run(ctx context.Context) {
	backoff := 0
	for {
		if ctx.Err() != nil {
			return
		}
		if e.events == nil {
			e.logger.Error("engine has no event source")
			return
		}
		err := e.events.Run(ctx, engineSink{engine: e, ctx: ctx})
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, channel.ErrUnavailable) {
			e.logger.Debug("channel is reachable but not logged in")
			if !sleep(ctx, 10*time.Second) {
				return
			}
			backoff = 0
			continue
		}
		if err == nil {
			err = errors.New("event stream ended")
		}
		backoff++
		delay := process.RetryDelay(backoff)
		e.logger.Warn("event stream failed; reconnecting", "error", err, "retry_in", delay.String())
		if !sleep(ctx, delay) {
			return
		}
	}
}

// Go: engineSink 是一个很小的适配结构：它满足 channel.EventSink，
// 把事件源（适配器）的调用转交给 engine。用值接收者是因为它只有两个字段
// 且不可变；方法集是值 + 指针，所以 engineSink{...} 可以直接当接口用。
type engineSink struct {
	engine *Engine
	ctx    context.Context
}

func (s engineSink) Submit(_ context.Context, event channel.Event) error {
	return s.engine.SubmitEvent(event)
}

// SubmitEvent accepts one event from any source: the in-process adapter stream
// or an extension session's POST /events batch. Message handling must not run
// on the HTTP request context, which ends as soon as the batch is acknowledged,
// so every conversation-scoped event goes through the sequencer, whose worker
// owns processing. Account status is cheap last-writer-wins state and is applied
// inline.
//
// The return value tells the caller whether the host accepted the event:
// channel.ErrBackpressure means the per-conversation queue is full and the
// extension endpoint answers 429.
func (e *Engine) SubmitEvent(event channel.Event) error {
	if event.Type == channel.EventAccountStatus {
		e.applyAccountStatus(event)
		return nil
	}
	if e.sequence != nil {
		return e.sequence.submit(event)
	}
	e.processEvent(event)
	return nil
}

func (e *Engine) applyAccountStatus(event channel.Event) {
	if event.Account == nil {
		return
	}
	e.status.Set(event.ChannelID, *event.Account)
	e.logger.Debug("channel account status",
		"channel", event.ChannelID, "state", event.Account.State, "reason", event.Account.Reason)
}

// processEvent runs one conversation-scoped event on the sequencer's worker:
// recall bookkeeping or message ingest. It must stay synchronous so a lane's
// events are applied in the order the sequencer chose.
func (e *Engine) processEvent(event channel.Event) {
	if event.Type == channel.EventAccountStatus {
		e.applyAccountStatus(event)
		return
	}
	if event.Type == channel.EventMessageRecalled {
		e.recordRecall(event)
		return
	}
	incoming, ok := inboundFromEvent(event)
	if !ok {
		return
	}
	e.scopeInbound(&incoming)
	e.resolveTrigger(context.Background(), &incoming)
	e.dispatch(incoming)
}

// resolveTrigger computes the dispatch view and records the one plugin a
// message triggers. Wake mode defaults to addressed for groups and owner-only
// for private chats; optional settings let an administrator override the mode
// per conversation or channel and name a channel owner.
func (e *Engine) resolveTrigger(ctx context.Context, in *Inbound) {
	conversationID := in.SenderID
	if in.RoomID != "" {
		conversationID = in.RoomID
	}
	if conversationID == "" {
		conversationID = in.ReceiverID
	}
	in.DispatchBody = in.Body
	in.DispatchMentions = append([]channel.Actor(nil), in.Mentions...)

	// Groups require an explicit wake; private chats wake only for the channel
	// owner unless an administrator opts the channel/conversation into ambient.
	mode := dispatch.ModeOwner
	if in.ChatType == string(channel.ChatGroup) {
		mode = dispatch.ModeAddressed
	}
	if value, ok := e.setting(ctx, "conversation."+conversationID+".mode"); ok {
		mode = validMode(value, mode)
	} else if value, ok := e.setting(ctx, "channel."+string(in.ChannelID)+".mode"); ok {
		mode = validMode(value, mode)
	}
	owner := e.isOwner(ctx, in.ChannelID, in.SenderID)

	var account channel.Account
	if e.status != nil {
		account, _ = e.status.Account(in.ChannelID)
	}
	result := dispatch.Evaluate(dispatch.Input{
		Body:     in.Body,
		Mentions: in.Mentions,
		Quote:    in.Quote,
		BotID:    dispatch.ScopeBotID(in.ChannelID, account.ID),
		Owner:    owner,
		Mode:     mode,
	})
	in.DispatchBody = result.Body
	in.DispatchMentions = result.Mentions
	in.WakeReason = string(result.Reason)
	if !result.Awake {
		return
	}
	// /bot belongs to the host and takes priority over every plugin trigger.
	if owner {
		if command, ok := dispatch.BotCommandBody(result.Body); ok {
			in.BotCommand = command
			in.IsBotCommand = true
			in.TriggeredPlugin = ""
			return
		}
	}
	if e.triggers == nil {
		return
	}
	if plugin, args, ok := e.triggers.Match(result.Body); ok {
		in.TriggeredPlugin = plugin
		in.TriggerArgs = args
		e.logger.Debug("plugin trigger matched", "channel", in.ChannelID,
			"plugin", plugin, "trigger", triggeredTrigger(*in, e.triggers),
			"args_len", len(args), "wake", in.WakeReason)
	}
}

// routingSettingTTL bounds how stale owner/mode changes may be. The settings
// table is tiny; reading it as a whole avoids two queries per message.
const routingSettingTTL = 5 * time.Second

// setting reads one optional routing setting. Missing settings are normal.
func (e *Engine) setting(ctx context.Context, key string) (string, bool) {
	if e.store == nil {
		return "", false
	}
	e.routingMu.RLock()
	if time.Since(e.routingAt) < routingSettingTTL {
		value, ok := e.routing[key]
		e.routingMu.RUnlock()
		return value, ok
	}
	e.routingMu.RUnlock()

	queryCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	values, err := e.store.ListSettings(queryCtx)
	if err != nil {
		return "", false
	}
	for name, value := range values {
		values[name] = strings.TrimSpace(value)
	}
	e.routingMu.Lock()
	e.routing = values
	e.routingAt = time.Now()
	value, ok := values[key]
	e.routingMu.Unlock()
	return value, ok
}

// validMode accepts only the documented mode names. A typo in the settings
// table must not silently open the channel to every sender.
func validMode(value string, fallback dispatch.Mode) dispatch.Mode {
	switch dispatch.Mode(strings.TrimSpace(value)) {
	case dispatch.ModeAmbient:
		return dispatch.ModeAmbient
	case dispatch.ModeAddressed:
		return dispatch.ModeAddressed
	case dispatch.ModeOwner:
		return dispatch.ModeOwner
	default:
		return fallback
	}
}

// isOwner reports whether sender is the configured owner of this channel. An
// unconfigured channel has no owner, so /bot is unavailable there.
func (e *Engine) isOwner(ctx context.Context, id channel.ChannelID, senderID string) bool {
	owner, ok := e.setting(ctx, "channel."+string(id)+".owner")
	if !ok || owner == "" {
		return false
	}
	if owner == senderID {
		return true
	}
	// The panel labels this field "平台账号 ID", so accept the native id too;
	// host-architecture.md documents the fully scoped <channelId>/<nativeId>
	// form. senderID is always scoped by the time this runs.
	prefix := string(id) + "/"
	return strings.HasPrefix(senderID, prefix) && owner == strings.TrimPrefix(senderID, prefix)
}

// SetPluginDispatcher attaches the plugin runtime's delivery entry point.
func (e *Engine) SetPluginDispatcher(deliver func(context.Context, dispatch.Delivery)) {
	e.deliver = deliver
}

// SetRecallDispatcher attaches the plugin runtime's message.recalled entry
// point. Recall delivery is notification-only; the runtime fans it out to
// plugins that subscribed to the event.
func (e *Engine) SetRecallDispatcher(deliver func(context.Context, dispatch.RecallDelivery)) {
	e.deliverRecall = deliver
}

// SetBotCommandHandler attaches the host /bot command executor.
func (e *Engine) SetBotCommandHandler(handler func(context.Context, dispatch.BotCommand)) {
	e.botCommand = handler
}

// SetChannelStatus attaches the shared account-state registry. It is optional;
// without it the engine still sends, it just cannot fail fast on a known
// logged-out channel.
func (e *Engine) SetChannelStatus(status *channelstatus.Registry) {
	e.status = status
}

// SetTriggerTable attaches the host trigger/observer registry. Without it the
// engine still ingests every message but records no triggered_plugin.
func (e *Engine) SetTriggerTable(table *dispatch.Table) {
	e.triggers = table
}

// SetBlobStore attaches the host media directory. Before a message is stored,
// staged blobs referenced by its segments are promoted to permanent entries so
// an extension's short-lived upload cannot expire while the message remains.
func (e *Engine) SetBlobStore(blobs channel.BlobStore) {
	e.blobs = blobs
}

// Go: 每个事件起一个 goroutine，调用方（SSE 读循环）立即返回。goroutine
// 里用独立的 context.Background() + WithTimeout，是因为调用方传入的 ctx
// 属于那条 SSE 连接——重连时它会被取消，不能让它连带取消正在处理的消息。
// dispatch ingests one message and delivers it to plugins. It runs on the
// sequencer's per-conversation worker, so it must stay synchronous: a
// goroutine here would let the next event overtake this one.
func (e *Engine) dispatch(incoming Inbound) {
	conversation := incoming.SenderID
	if incoming.RoomID != "" {
		conversation = incoming.RoomID
	}
	ingestCtx, ingestCancel := context.WithTimeout(context.Background(), time.Minute)
	defer ingestCancel()
	// ingest promotes staged blobs and backfills quoted media on the Inbound
	// itself, so pass it by pointer: the delivery view below must be built from
	// the enriched copy, not from what the adapter sent.
	ingested, keep, err := e.ingest(ingestCtx, &incoming)
	if err != nil {
		e.logger.Error("message ingest failed", "conversation", conversation, "error", err)
		_ = e.store.AddError(context.Background(), "engine", err.Error(), incoming.ExternalID)
		return
	}
	if ingested.id > 0 {
		e.flushPendingRecall(ingested.message, ingested.id)
	}
	if !keep {
		return
	}
	if incoming.IsBotCommand {
		if e.botCommand != nil {
			e.botCommand(ingestCtx, dispatch.BotCommand{
				ChannelID:      incoming.ChannelID,
				ConversationID: conversation,
				ChatType:       channel.ChatType(incoming.ChatType),
				SenderID:       incoming.SenderID,
				Command:        incoming.BotCommand,
			})
		}
		return
	}
	if incoming.WakeReason == "" || e.deliver == nil {
		return
	}
	// incoming was rewritten in place by ingest; its Quote now carries the
	// promoted/backfilled blob ids that inlineQuoteMedia needs.
	delivery := e.deliveryView(incoming, ingested)
	delivery.Quote = e.inlineQuoteMedia(ingestCtx, delivery.Quote)
	e.deliver(ingestCtx, delivery)
}

// quoteInlineLimit is the total quoted-message media size the host inlines for
// a plugin. Above it, the plugin only receives blob references.
const quoteInlineLimit = 4 << 20

// inlineQuoteMedia fills Media.Data for a quoted message whose media total
// stays under quoteInlineLimit. Missing or expired blobs keep their reference;
// an oversized quote keeps every reference and carries no partial inline data.
func (e *Engine) inlineQuoteMedia(ctx context.Context, quote *channel.Quote) *channel.Quote {
	if quote == nil || e.blobs == nil || len(quote.Segments) == 0 {
		return quote
	}
	segments := make([]channel.Segment, len(quote.Segments))
	copy(segments, quote.Segments)
	budget := int64(quoteInlineLimit)
	for index := range segments {
		media := segments[index].Media
		if media == nil || media.Source != channel.MediaSourceBlob || media.BlobID == "" || len(media.Data) > 0 {
			continue
		}
		reader, err := e.blobs.Open(ctx, media.BlobID)
		if err != nil {
			continue
		}
		data, readErr := io.ReadAll(io.LimitReader(reader, budget+1))
		_ = reader.Close()
		if readErr != nil {
			continue
		}
		if int64(len(data)) > budget {
			return quote
		}
		budget -= int64(len(data))
		owned := *media
		owned.Data = data
		owned.Size = int64(len(data))
		segments[index].Media = &owned
	}
	copied := *quote
	copied.Segments = segments
	return &copied
}

// deliveryView converts what ingest learned into the dispatch view handed to
// plugins. Identities stay channel-scoped; only the adapter wire path strips
// them.
func (e *Engine) deliveryView(incoming Inbound, ingested ingestedMessage) dispatch.Delivery {
	chatType := channel.ChatType(incoming.ChatType)
	return dispatch.Delivery{
		ChannelID: incoming.ChannelID,
		Conversation: channel.Conversation{
			ChannelID: incoming.ChannelID,
			ID:        ingested.conversationID,
			ChatType:  chatType,
			Name:      incoming.RoomName,
		},
		MessageID:       ingested.id,
		ExternalID:      incoming.ExternalID,
		Sender:          channel.Actor{ChannelID: incoming.ChannelID, ID: incoming.SenderID, Name: incoming.SenderName},
		Body:            incoming.DispatchBody,
		Segments:        incoming.Segments,
		Mentions:        incoming.DispatchMentions,
		Quote:           incoming.Quote,
		Trigger:         triggeredTrigger(incoming, e.triggers),
		Args:            incoming.TriggerArgs,
		TriggeredPlugin: incoming.TriggeredPlugin,
		WakeReason:      incoming.WakeReason,
		ReceivedAt:      incoming.Timestamp,
	}
}

func triggeredTrigger(incoming Inbound, table *dispatch.Table) string {
	if incoming.TriggeredPlugin == "" || table == nil {
		return ""
	}
	for trigger, owner := range table.Triggers() {
		if owner == incoming.TriggeredPlugin {
			return trigger
		}
	}
	return ""
}

// ingestedMessage carries what ingest learned about one inbound message.
type ingestedMessage struct {
	account        channel.Account
	message        domain.Message
	conversationID string
	id             int64
}

// promoteSegments turns staging blob IDs into permanent entries. The returned
// slice owns its media values: the event may still be referenced by the adapter
// or extension that submitted it.
func (e *Engine) promoteSegments(ctx context.Context, segments []channel.Segment) []channel.Segment {
	if e.blobs == nil || len(segments) == 0 {
		return segments
	}
	promoter, canPromote := e.blobs.(channel.BlobPromoter)
	if !canPromote {
		return segments
	}
	promoted := make([]channel.Segment, len(segments))
	copy(promoted, segments)
	for index := range promoted {
		attachment := promoted[index].Media
		if attachment == nil || attachment.Source != channel.MediaSourceBlob || attachment.BlobID == "" {
			continue
		}
		owned := *attachment
		blob, err := promoter.Promote(ctx, owned.BlobID)
		if err == nil {
			owned.BlobID = blob.ID
			owned.Size = blob.Size
			// A known encoding is authoritative: MIME follows the codec, not
			// the Content-Type the adapter used for staging.
			if mime := channel.MediaMIMEForEncoding(owned.Encoding); mime != "" {
				owned.MIME = mime
			} else if owned.MIME == "" {
				owned.MIME = blob.MIME
			}
		} else {
			e.logger.Debug("promote inbound blob", "blob_id", owned.BlobID, "error", err)
		}
		// Assign even on failure: the copy must not alias the event's media.
		promoted[index].Media = &owned
	}
	return promoted
}

// ingest persists an inbound message and queues name lookups. It does no
// routing, so it can run before the per-conversation lock: a slow AI turn must
// not postpone saving later messages. keep is false for duplicates (Core may
// replay the stream), self messages and empty text.
//
// incoming is a pointer because promotion and quote backfill rewrite its
// Segments and Quote in place. The caller must build the delivery view from the
// same Inbound afterwards: a by-value parameter used to leave dispatch with the
// adapter's original quote, so inlineQuoteMedia never saw a blob id to read.
func (e *Engine) ingest(ctx context.Context, incoming *Inbound) (ingestedMessage, bool, error) {
	account, err := e.accountFor(ctx, incoming.ChannelID)
	if err != nil && !errors.Is(err, channel.ErrUnavailable) {
		return ingestedMessage{}, false, err
	}
	conversationID := incoming.SenderID
	if incoming.RoomID != "" {
		conversationID = incoming.RoomID
	}
	if conversationID == "" {
		conversationID = incoming.ReceiverID
	}
	if conversationID == "" {
		return ingestedMessage{}, false, errors.New("message has no conversation identity")
	}
	incoming.Segments = e.promoteSegments(ctx, incoming.Segments)
	// Quoted media is persisted in QuoteJSON too, so its staging blobs must be
	// promoted alongside the message's own segments before the row is saved.
	//
	// Quote gets a local copy rather than being mutated in place because the
	// *Quote still belongs to the adapter's event, while the segment write-back
	// above rewrites only this Inbound's slice header. Installing the copy back
	// on incoming is therefore the only way dispatch can see the promoted and
	// backfilled quote. It previously looked like the same write-back as
	// Segments, but ingest took Inbound by value, so neither assignment reached
	// the caller: the row had the media while the delivery view did not.
	if incoming.Quote != nil {
		quote := *incoming.Quote
		quote.Segments = e.promoteSegments(ctx, quote.Segments)
		// Some adapters (WeChat replies, for example) only receive an encrypted
		// CDN reference for quoted media and send the quote as text. The original
		// message is usually already stored with a permanent blob, so persist the
		// blob reference in QuoteJSON instead of leaving plugins with no media.
		quote.Segments = e.backfillQuoteMedia(ctx, incoming.ChannelID, conversationID, &quote)
		incoming.Quote = &quote
	}
	isSelf := account.ID != "" && incoming.wireSenderID() == account.ID
	message := domain.Message{
		ChannelID:        string(incoming.ChannelID),
		ExternalID:       incoming.ExternalID,
		EventID:          incoming.EventID,
		ConversationID:   conversationID,
		ConversationName: incoming.RoomName,
		ChatType:         incoming.ChatType,
		RoomID:           incoming.RoomID,
		SenderID:         incoming.SenderID,
		SenderName:       incoming.SenderName,
		Direction:        domain.DirectionInbound,
		Kind:             string(incoming.Kind),
		MessageType:      incoming.MessageType,
		Body:             incoming.Body,
		AIText:           incoming.Body,
		SegmentsJSON:     encodeSegments(incoming.Segments),
		PassthroughJSON:  encodePassthrough(incoming.Passthrough),
		MentionsJSON:     encodeMentions(incoming.Mentions),
		QuoteJSON:        encodeQuote(incoming.Quote),
		ReplyToID:        replyToID(incoming.ReplyTo),
		Timestamp:        incoming.Timestamp,
		Mentioned:        incoming.MentionedFor(account),
		QuotedBot:        incoming.QuotedBotFor(account),
		TriggeredPlugin:  incoming.TriggeredPlugin,
	}
	if incoming.Quote != nil {
		message.QuoteSender = incoming.Quote.Sender.ID
		message.QuoteText = incoming.Quote.Text
	}
	if isSelf {
		message.Direction = domain.DirectionOutbound
	}
	id, inserted, err := e.store.SaveMessage(ctx, message)
	if err != nil {
		return ingestedMessage{}, false, err
	}
	if !inserted {
		// The row already exists (adapter replay). Return it so a queued recall
		// can still notify plugins; the caller will not ingest or dispatch it
		// again.
		return ingestedMessage{account: account, message: message, conversationID: conversationID, id: id}, false, nil
	}
	ingested := ingestedMessage{account: account, message: message, conversationID: conversationID, id: id}
	if names := e.nameResolverFor(incoming.ChannelID); names != nil {
		if incoming.RoomID != "" {
			// Only queue a group while its display name is unknown; the
			// resolver already rate limits, and this keeps the queue quiet
			// after the first successful lookup.
			if conversation, found, err := e.store.GetConversation(ctx, incoming.RoomID); err == nil &&
				(!found || strings.TrimSpace(conversation.Title) == "") {
				names.EnqueueGroup(incoming.RoomID, false)
			}
		} else if !isSelf && strings.TrimSpace(incoming.SenderID) != "" {
			if name, _, found, err := e.store.Contact(ctx, incoming.SenderID); err == nil &&
				(!found || strings.TrimSpace(name) == "") {
				names.EnqueueContact(incoming.SenderID, false)
			}
		}
	}
	if isSelf {
		return ingested, false, e.store.MarkIgnored(ctx, id, "self_message")
	}
	if strings.TrimSpace(incoming.Body) == "" && incoming.MessageType == "text" {
		return ingested, false, e.store.MarkIgnored(ctx, id, "empty")
	}
	return ingested, true, nil
}

// backfillQuoteMedia completes a quote that carries no media with the blob
// segments of the stored message it refers to. It is best-effort: a lookup
// failure or a missing original leaves the adapter's text fallback untouched.
// Only a message from the same conversation may supply the media: persisting a
// foreign conversation's blob in QuoteJSON would let a plugin read it under
// this conversation's authorization.
func (e *Engine) backfillQuoteMedia(ctx context.Context, channelID channel.ChannelID, conversationID string, quote *channel.Quote) []channel.Segment {
	segments, err := quoteref.Resolve(ctx, e.store.MessageByExternalID, string(channelID), quote,
		func(source domain.Message) bool { return source.ConversationID == conversationID })
	if err != nil {
		e.logger.Debug("resolve quoted media", "error", err)
		if quote == nil {
			return nil
		}
		return quote.Segments
	}
	return segments
}

func encodeSegments(segments []channel.Segment) string {
	if len(segments) == 0 {
		return ""
	}
	encoded, err := json.Marshal(segments)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// encodeMentions persists the ordered @ relationship. IDs and channel IDs are
// already scoped by scopeInbound, so history readers can compare them directly.
func encodeMentions(mentions []channel.Actor) string {
	if len(mentions) == 0 {
		return "[]"
	}
	encoded, err := json.Marshal(mentions)
	if err != nil {
		return "[]"
	}
	return string(encoded)
}

// encodeQuote persists the complete quoted message. Adapter-private restore
// data and inline media bytes are stripped: the quote is history material, not
// an operation target, and blob references keep the row small.
func encodeQuote(quote *channel.Quote) string {
	if quote == nil {
		return ""
	}
	sanitized := *quote
	sanitized.Ref.RestoreData = nil
	sanitized.Segments = sanitizeQuoteSegments(quote.Segments)
	encoded, err := json.Marshal(sanitized)
	if err != nil {
		return ""
	}
	return string(encoded)
}

func sanitizeQuoteSegments(segments []channel.Segment) []channel.Segment {
	if len(segments) == 0 {
		return nil
	}
	result := make([]channel.Segment, len(segments))
	for index, segment := range segments {
		result[index] = segment
		if segment.Media == nil {
			continue
		}
		media := *segment.Media
		media.Data = nil
		if media.Thumbnail != nil {
			thumbnail := *media.Thumbnail
			thumbnail.Data = nil
			media.Thumbnail = &thumbnail
		}
		result[index].Media = &media
	}
	return result
}

func encodePassthrough(passthrough *channel.Passthrough) string {
	if passthrough == nil || len(passthrough.Data) == 0 {
		return ""
	}
	return string(passthrough.Data)
}

func replyToID(reference *channel.MessageRef) string {
	if reference == nil {
		return ""
	}
	return reference.ID
}

func (e *Engine) accountFor(ctx context.Context, id channel.ChannelID) (channel.Account, error) {
	if provider := e.accounts[id]; provider != nil {
		account, err := provider.Account(ctx)
		if err == nil && account.ID != "" {
			return account, nil
		}
		if err != nil && !errors.Is(err, channel.ErrUnavailable) {
			return channel.Account{}, err
		}
	}
	if e.status != nil {
		if account, ok := e.status.Account(id); ok && account.ID != "" {
			return account, nil
		}
	}
	if e.defaultAccount != nil {
		return e.defaultAccount.Account(ctx)
	}
	return channel.Account{}, channel.ErrUnavailable
}

// SetChannelAccount attaches the adapter that reports the bot identity for one
// channel. Mention matching and outbound attribution are channel-scoped.
func (e *Engine) SetChannelAccount(id channel.ChannelID, provider AccountProvider) {
	if provider == nil {
		delete(e.accounts, id)
		return
	}
	e.accounts[id] = provider
}

// SetAccountProvider attaches a fallback account provider for hosts that only
// serve one channel. Multi-channel hosts should use SetChannelAccount.
func (e *Engine) SetAccountProvider(provider AccountProvider) {
	e.defaultAccount = provider
}
