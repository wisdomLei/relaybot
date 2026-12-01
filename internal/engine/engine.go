// Package engine consumes channel events, persists every message, routes it
// (host command → plugin command → keyword), and sends replies through
// ChannelHub. It never talks to a platform client directly.
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"relaybot/channel"
	"relaybot/internal/channelhub"
	"relaybot/internal/channelstatus"
	"relaybot/internal/config"
	"relaybot/internal/directory"
	"relaybot/internal/domain"
	"relaybot/internal/hostcmd"
	"relaybot/internal/perm"
	"relaybot/internal/pluginabi"
	"relaybot/internal/process"
	"relaybot/internal/store"
)

// AccountProvider is the adapter surface the engine needs: the logged-in bot
// identity used for mention matching and outbound attribution.
type AccountProvider interface {
	Account(ctx context.Context) (channel.Account, error)
}

// PluginRunner is the supervisor surface used by the message engine.
type PluginRunner interface {
	Call(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error)
	CallCommand(ctx context.Context, pluginID string, invocation pluginabi.Invocation) error
}

// QuoteArmer is implemented by supervisors that can make a plugin's command
// reply quote the message that triggered it. It is optional so existing test
// fakes stay valid.
type QuoteArmer interface {
	ArmQuote(pluginID, target string, message channel.Message)
	ClearQuote(pluginID, target string)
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
	quoteRefs      map[channel.ChannelID]QuoteReference
	accounts       map[channel.ChannelID]AccountProvider
	legacyIDs      map[channel.ChannelID]bool
	defaultAccount AccountProvider
	status         *channelstatus.Registry
	plugins        PluginRunner
	names          NameEnqueuer
	nameResolvers  map[channel.ChannelID]NameEnqueuer
	blobs          channel.BlobStore
	logger         *slog.Logger

	perms *perm.Resolver
	host  *hostcmd.Handler

	// Go: workers 是带缓冲的 channel，这里当“信号量”用：容量 8 表示最多
	// 8 条消息同时进入路由；发送/接收一个空 struct{} 只是占位，不传数据。
	workers chan struct{}
	locks   keyedLocks
}

func New(cfg config.Config, st *store.Store, supervisor PluginRunner, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	resolver := perm.NewResolver(st)
	// Go: “带逗号 ok”的类型断言。supervisor 的静态类型只有 PluginRunner，
	// 但运行时可能是也实现了 PluginToggler 的具体类型；断言失败时 candidate
	// 是 nil，我们就把可选能力留空，调用方据此降级。
	var toggler hostcmd.PluginToggler
	if candidate, ok := supervisor.(hostcmd.PluginToggler); ok {
		toggler = candidate
	}
	return &Engine{
		cfg: cfg, store: st, plugins: supervisor,
		logger:        logger.With("component", "engine"),
		perms:         resolver,
		host:          hostcmd.New(st, toggler, resolver, logger),
		workers:       make(chan struct{}, 8),
		locks:         keyedLocks{locks: make(map[string]*lockRef)},
		quoteRefs:     make(map[channel.ChannelID]QuoteReference),
		accounts:      make(map[channel.ChannelID]AccountProvider),
		legacyIDs:     make(map[channel.ChannelID]bool),
		nameResolvers: make(map[channel.ChannelID]NameEnqueuer),
	}
}

// SetDirectory installs the channel-neutral group-name resolver used by host
// commands. It is optional; without it name lookup reports itself unavailable
// and only explicit group IDs work.
func (e *Engine) SetDirectory(dir directory.Resolver) {
	if e != nil && e.host != nil {
		e.host.SetDirectory(dir)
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

// SetQuoteReference attaches the adapter that can turn an inbound message into
// a platform quote reference. It is per channel because restoring a quote is
// adapter-specific and must never cross a channel boundary.
func (e *Engine) SetQuoteReference(id channel.ChannelID, reference QuoteReference) {
	if reference == nil {
		delete(e.quoteRefs, id)
		return
	}
	e.quoteRefs[id] = reference
}

func (e *Engine) quoteReferenceFor(id channel.ChannelID) QuoteReference {
	return e.quoteRefs[id]
}

// SetRawIdentityChannels marks adapters that already emit globally unique ids
// (for example an existing WeChat deployment whose rows predate channel
// namespacing). New adapters are scoped automatically.
func (e *Engine) SetRawIdentityChannels(ids ...channel.ChannelID) {
	for _, id := range ids {
		if id != "" {
			e.legacyIDs[id] = true
		}
	}
}

// scopedIdentity namespaces host-owned identities so two platforms can both
// have group "123456" without merging their history, ACL, roles or plugin
// state. The operation is idempotent.
func (e *Engine) scopedIdentity(id channel.ChannelID, external string) string {
	if external == "" || id == "" || e.legacyIDs[id] {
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
	if in.ChannelID == "" || e.legacyIDs[in.ChannelID] {
		return
	}
	in.RoomID = e.scopedIdentity(in.ChannelID, in.RoomID)
	in.SenderID = e.scopedIdentity(in.ChannelID, in.SenderID)
	in.ReceiverID = e.scopedIdentity(in.ChannelID, in.ReceiverID)
	for index := range in.Mentions {
		in.Mentions[index].ID = e.scopedIdentity(in.ChannelID, in.Mentions[index].ID)
	}
}

// nativeIdentity is the inverse of scopedIdentity for values that must go back
// to the platform, such as mentions a plugin copied from a scoped sender id.
func (e *Engine) nativeIdentity(id channel.ChannelID, value string) string {
	if id == "" || e.legacyIDs[id] {
		return value
	}
	return strings.TrimPrefix(value, string(id)+"/")
}

func (e *Engine) nativeMentions(id channel.ChannelID, mentions []string) []string {
	if len(mentions) == 0 {
		return nil
	}
	result := make([]string, 0, len(mentions))
	for _, mention := range mentions {
		if value := strings.TrimSpace(e.nativeIdentity(id, mention)); value != "" {
			result = append(result, value)
		}
	}
	return result
}

// SetEventSource attaches the channel that feeds inbound messages. Run needs
// one; the engine has no platform fallback of its own.
func (e *Engine) SetEventSource(source channel.EventSource) {
	e.events = source
}

// QuoteReference is an adapter-bound quote operation. It must never cross a
// channel boundary or be constructed by a plugin.
type QuoteReference interface {
	ReplyReference(message channel.Message) *channel.Outbound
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
// on the HTTP request context, which ends as soon as the batch is acknowledged;
// dispatch already detaches into its own goroutine.
func (e *Engine) SubmitEvent(event channel.Event) error {
	if event.Type == channel.EventAccountStatus {
		if event.Account != nil {
			e.status.Set(event.ChannelID, *event.Account)
			e.logger.Debug("channel account status",
				"channel", event.ChannelID, "state", event.Account.State, "reason", event.Account.Reason)
		}
		return nil
	}
	incoming, ok := inboundFromEvent(event)
	if !ok {
		return nil
	}
	e.scopeInbound(&incoming)
	e.dispatch(context.Background(), incoming)
	return nil
}

// SetChannelStatus attaches the shared account-state registry. It is optional;
// without it the engine still sends, it just cannot fail fast on a known
// logged-out channel.
func (e *Engine) SetChannelStatus(status *channelstatus.Registry) {
	e.status = status
}

// SetBlobStore attaches the host media directory. Before a message is stored,
// staged blobs referenced by its segments are promoted to permanent entries so
// an extension's short-lived upload cannot expire while the message remains.
func (e *Engine) SetBlobStore(blobs channel.BlobStore) {
	e.blobs = blobs
}

// sendOutbound refuses a known-unavailable channel before queueing a command.
// The adapter's send would eventually fail too, but with a generic timeout that
// the console cannot explain; the reported state gives the user a reason.
func (e *Engine) sendOutbound(ctx context.Context, incoming Inbound, request channel.Outbound) (channel.Receipt, error) {
	if reason, unavailable := e.status.Unavailable(incoming.ChannelID); unavailable {
		return channel.Receipt{}, fmt.Errorf("%w: %s is unavailable: %s",
			channel.ErrUnavailable, incoming.ChannelID, reason)
	}
	return e.hub.Send(ctx, incoming.ChannelID, request)
}

// Go: 每个事件起一个 goroutine，调用方（SSE 读循环）立即返回。goroutine
// 里用独立的 context.Background() + WithTimeout，是因为调用方传入的 ctx
// 属于那条 SSE 连接——重连时它会被取消，不能让它连带取消正在处理的消息。
// 并发上限由 workers 信号量控制，同一会话的串行由 e.locks 保证。
func (e *Engine) dispatch(ctx context.Context, incoming Inbound) {
	conversation := incoming.SenderID
	if incoming.RoomID != "" {
		conversation = incoming.RoomID
	}
	go func() {
		// Ingest runs before the worker slot and the conversation lock. A slow
		// AI turn in this conversation must not delay saving (and showing) a
		// message that arrived while the model was still answering: the inbound
		// row would otherwise be persisted only after that turn finished.
		ingestCtx, ingestCancel := context.WithTimeout(context.Background(), time.Minute)
		ingested, keep, err := e.ingest(ingestCtx, incoming)
		ingestCancel()
		if err != nil {
			e.logger.Error("message ingest failed", "conversation", conversation, "error", err)
			_ = e.store.AddError(context.Background(), "engine", err.Error(), incoming.ExternalID)
			return
		}
		if !keep {
			return
		}
		// The worker slot is acquired inside the goroutine on purpose. The
		// stream callback runs on the SSE read loop; waiting for a slot there
		// would stop reading Core's message stream whenever every worker is
		// busy with a slow AI turn.
		select {
		case e.workers <- struct{}{}:
		case <-ctx.Done():
			return
		}
		defer func() { <-e.workers }()
		// Go: lock 返回一个“解锁函数”，配合 defer 使用；defer 是后进先出，
		// 所以下面的 cancel 会先于 unlock 执行，顺序上是安全的。
		unlock := e.locks.lock(conversation)
		defer unlock()
		handleCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := e.route(handleCtx, incoming, ingested); err != nil {
			e.logger.Error("message handling failed", "conversation", conversation, "error", err)
			_ = e.store.AddError(context.Background(), "engine", err.Error(), incoming.ExternalID)
		}
	}()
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
			if owned.MIME == "" {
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
func (e *Engine) ingest(ctx context.Context, incoming Inbound) (ingestedMessage, bool, error) {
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
		ReplyToID:        replyToID(incoming.ReplyTo),
		Timestamp:        incoming.Timestamp,
		Mentioned:        incoming.MentionedFor(account),
		QuotedBot:        incoming.QuotedBotFor(account),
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
		return ingestedMessage{}, false, nil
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

// handle ingests and routes one message. dispatch uses the two steps
// separately so persistence never waits for a slow turn; this combined form
// stays for callers and tests that handle a single message.
func (e *Engine) handle(ctx context.Context, incoming Inbound) error {
	e.scopeInbound(&incoming)
	ingested, keep, err := e.ingest(ctx, incoming)
	if err != nil || !keep {
		return err
	}
	return e.route(ctx, incoming, ingested)
}

func (e *Engine) accountFor(ctx context.Context, id channel.ChannelID) (channel.Account, error) {
	if provider := e.accounts[id]; provider != nil {
		return provider.Account(ctx)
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

// lock 返回一个函数而不是 *sync.Mutex，是为了让“用完就删”成为可能：
// 引用计数归零时条目从 map 中删除，长时间运行也不会为每个会话永久占内存。
// Go: 返回闭包（defer unlock()）比返回 mutex 更安全，调用方不容易忘记解锁。
func (k *keyedLocks) lock(key string) func() {
	k.mu.Lock()
	ref := k.locks[key]
	if ref == nil {
		ref = &lockRef{}
		k.locks[key] = ref
	}
	ref.refs++
	k.mu.Unlock()
	ref.mu.Lock()
	return func() {
		ref.mu.Unlock()
		k.mu.Lock()
		ref.refs--
		if ref.refs == 0 {
			delete(k.locks, key)
		}
		k.mu.Unlock()
	}
}
