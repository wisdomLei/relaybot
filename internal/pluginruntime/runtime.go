// Package pluginruntime is the host-side session plugin runtime. It owns the
// online plugin registry, maps manifests into the dispatch table and tool
// index, delivers dispatch views, and implements the v1 host services.
//
// Plugins never call an adapter or touch the database. Everything leaves this
// package through the channel hub after capability validation, and every
// dispatch decision comes from internal/dispatch.
package pluginruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/internal/blobsign"
	"github.com/wisdomLei/relaybot/internal/channelhub"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/hostlimits"
	"github.com/wisdomLei/relaybot/internal/jsonschema"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// MediaStore is the subset of the host blob store the runtime needs. The
// concrete blobstore.Store satisfies it.
type MediaStore interface {
	channel.BlobStore
	Stat(id string) (channel.Blob, error)
	Promote(ctx context.Context, id string) (channel.Blob, error)
}

// Runtime holds the live plugin sessions. Sessions are keyed by extension id;
// a re-registration replaces the previous pointer, and removal compares the
// pointer so a stale session cannot evict its replacement.
type Runtime struct {
	logger *slog.Logger
	store  *store.Store
	table  *dispatch.Table
	hub    *channelhub.Hub
	status *channelstatus.Registry
	blobs  MediaStore
	// blobSigner signs the short-lived download URLs media.read returns. A nil
	// signer makes media.read omit downloadUrl, so plugin downloads stay shut.
	blobSigner *blobsign.Signer
	data       string

	mu       sync.RWMutex
	sessions map[string]extserver.PluginSession
	tools    map[string]map[string]protocol.ToolDescriptor
	since    map[string]time.Time

	// pageUpdates rate-limits pages.update per plugin (30/hour). crossCalls
	// rate-limits cross-plugin tool calls per (caller, callee) (120/minute).
	// Both are process memory: a restart starts with empty windows.
	limitMu     sync.Mutex
	pageUpdates map[string][]time.Time
	crossCalls  map[string][]time.Time

	// crossPluginDeny makes a plugin's tools.call to another plugin require an
	// explicit grant. It is the stage-2 default; SetCrossPluginDeny(false) is
	// the one-switch rollback to the old "any approved tools.call works" rule.
	crossPluginDeny bool

	now        func() time.Time
	deliverTTL time.Duration

	// shutdownWait bounds how long uninstall waits for a plugin session to
	// disappear after a shutdown frame. Tests shorten it.
	shutdownWait time.Duration

	// background tracks the work PluginRegistered starts off the registration
	// path (the stored-settings push). Callers that close the database or
	// remove the data directory wait on it with WaitBackground instead of
	// racing a query from that goroutine.
	background sync.WaitGroup

	// installMu serialises package installation and process control. packages
	// is the host package root; runner is the local supervisor client.
	installMu       sync.Mutex
	packages        string
	runner          *pluginrunner.Client
	hostURL         string
	issueStartToken func(pluginID string, ttl time.Duration) (string, error)
}

func New(st *store.Store, table *dispatch.Table, hub *channelhub.Hub,
	status *channelstatus.Registry, blobs MediaStore, blobSigner *blobsign.Signer,
	dataDir string, logger *slog.Logger) *Runtime {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runtime{
		logger:          logger.With("component", "plugins"),
		store:           st,
		table:           table,
		hub:             hub,
		status:          status,
		blobs:           blobs,
		blobSigner:      blobSigner,
		data:            filepath.Join(dataDir, "plugins"),
		sessions:        make(map[string]extserver.PluginSession),
		tools:           make(map[string]map[string]protocol.ToolDescriptor),
		since:           make(map[string]time.Time),
		pageUpdates:     make(map[string][]time.Time),
		crossCalls:      make(map[string][]time.Time),
		crossPluginDeny: true,
		now:             time.Now,
		deliverTTL:      hostlimits.HostDeliveryTTLMs * time.Millisecond,
		shutdownWait:    pluginShutdownWait,
	}
}

// AcceptPlugin validates a manifest against the live trigger table before the
// extension server installs the session.
func (r *Runtime) AcceptPlugin(manifest protocol.Manifest) error {
	// A plugin may contribute only tools or observation; the contract allows an
	// empty trigger. Conflict treats an empty trigger as invalid, so only check
	// uniqueness when the plugin actually claims one.
	if strings.TrimSpace(manifest.Trigger) == "" {
		return nil
	}
	if err := r.table.Conflict(manifest.Trigger, manifest.ID); err != nil {
		return err
	}
	return nil
}

// PluginRegistered indexes a live plugin session.
func (r *Runtime) PluginRegistered(session extserver.PluginSession) {
	manifest := session.PluginManifest()
	id := session.ExtensionID()

	if err := os.MkdirAll(filepath.Join(r.data, id), 0o700); err != nil {
		r.logger.Warn("create plugin data directory", "plugin", id, "error", err)
	}

	tools := make(map[string]protocol.ToolDescriptor, len(manifest.Tools))
	for _, tool := range manifest.Tools {
		tools[tool.Name] = tool
	}
	r.mu.Lock()
	r.sessions[id] = session
	r.tools[id] = tools
	r.since[id] = time.Now()
	r.mu.Unlock()

	// Seed the host-side access row from the manifest the first time this
	// plugin registers. An existing row survives, so operator choices win.
	if r.store != nil {
		accessCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if err := r.store.EnsurePluginAccess(accessCtx, id, manifest.AccessMode(),
			manifest.DataScope(), manifest.SendScope()); err != nil {
			r.logger.Warn("seed plugin access", "plugin", id, "error", err)
		}
		// Reconcile the capability requests with the manifest: new services
		// become pending, dropped ones disappear, decisions survive.
		if err := r.store.SyncPluginCapabilities(accessCtx, id, manifest.Permissions); err != nil {
			r.logger.Warn("sync plugin capabilities", "plugin", id, "error", err)
		}
		// Registration replaces the page table as a whole. A plugin that stops
		// declaring pages therefore clears the old rows instead of leaving
		// clickable links behind.
		if err := r.store.ReplacePluginPages(accessCtx, id, manifest.Version, manifest.Pages); err != nil {
			r.logger.Warn("store plugin pages", "plugin", id, "error", err)
		}
		cancel()
	}

	err := r.table.Register(dispatch.Registration{
		PluginID: id,
		Trigger:  manifest.Trigger,
		Events:   manifest.Events,
	})
	if err != nil {
		r.logger.Error("register plugin dispatch", "plugin", id, "error", err)
		return
	}
	r.logger.Info("plugin online", "plugin", id,
		"trigger", manifest.Trigger, "tools", len(tools), "events", manifest.Events)

	// A plugin that re-registers gets the stored settings again, so a restart
	// never loses the configuration an administrator saved in the panel. This
	// runs in the background: registration is still writing the response, and
	// the plugin cannot open its command stream until it has the session token.
	if r.store != nil {
		r.background.Add(1)
		go func() {
			defer r.background.Done()
			configCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := r.PushConfig(configCtx, id); err != nil {
				r.logger.Warn("push plugin settings", "plugin", id, "error", err)
			}
		}()
	}
}

// WaitBackground waits for the background work PluginRegistered starts (the
// stored-settings push) to finish. The runtime has no owning process to shut
// down, so a caller that closes the database or removes a data directory waits
// here first; otherwise the push can query a closed database while the
// directory is being removed.
func (r *Runtime) WaitBackground() {
	r.background.Wait()
}

// PushConfig sends the stored settings document to one online plugin session.
// It is a no-op for a plugin that has no stored settings, and fails with
// ErrUnavailable when the plugin is not online.
func (r *Runtime) PushConfig(ctx context.Context, pluginID string) error {
	if r.store == nil {
		return nil
	}
	r.mu.RLock()
	session, ok := r.sessions[pluginID]
	r.mu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: plugin %q is not online", channel.ErrUnavailable, pluginID)
	}
	values, err := r.store.PluginConfigValues(ctx, pluginID)
	if err != nil {
		return err
	}
	if values == nil {
		return nil
	}
	return session.PushConfig(ctx, values)
}

// authorized reports whether a plugin may act right now. A plugin with
// undecided capability requests is pending: the session stays alive and visible
// in the panel, but nothing is delivered and every host service call is
// refused until an administrator decides. The database is authoritative and
// read on every check, so a revocation takes effect immediately.
func (r *Runtime) authorized(ctx context.Context, pluginID string) bool {
	if r.store == nil {
		return true
	}
	pending, err := r.store.PluginHasPendingCapabilities(ctx, pluginID)
	if err != nil {
		// Fail closed: an unreachable database must not widen access.
		r.logger.Warn("plugin capability check failed", "plugin", pluginID, "error", err)
		return false
	}
	if pending {
		r.logger.Debug("plugin pending authorization", "plugin", pluginID)
		return false
	}
	return true
}

// PluginRemoved forgets a session unless a replacement has already taken its
// place.
func (r *Runtime) PluginRemoved(session extserver.PluginSession) {
	id := session.ExtensionID()
	r.mu.Lock()
	current, ok := r.sessions[id]
	if !ok || current != session {
		r.mu.Unlock()
		return
	}
	delete(r.sessions, id)
	delete(r.tools, id)
	delete(r.since, id)
	r.mu.Unlock()
	r.table.Unregister(id)
	if r.store != nil {
		// Keep the title and url for the greyed-out card; only availability
		// changes. Re-registration writes available=1 again.
		if err := r.store.SetPluginPagesAvailable(context.Background(), id, false); err != nil {
			r.logger.Warn("mark plugin pages unavailable", "plugin", id, "error", err)
		}
	}
	r.logger.Info("plugin offline", "plugin", id)
}

func declaresEvent(manifest protocol.Manifest, event string) bool {
	for _, name := range manifest.Events {
		if name == event {
			return true
		}
	}
	return false
}

// Plugins returns the online plugin ids in stable order. It feeds /bot status.
func (r *Runtime) Plugins() []string {
	r.mu.RLock()
	result := make([]string, 0, len(r.sessions))
	for id := range r.sessions {
		result = append(result, id)
	}
	r.mu.RUnlock()
	sortStrings(result)
	return result
}

// Triggers returns a copy of trigger -> plugin id.
func (r *Runtime) Triggers() map[string]string { return r.table.Triggers() }

// Observers returns the plugin ids subscribed to one event type.
func (r *Runtime) Observers(event string) []string { return r.table.Observers(event) }

// Snapshot is the read-only view of one online plugin used by the admin
// panel. SettingsSchema is carried as raw JSON so the web layer can decide
// which form controls to render.
type Snapshot struct {
	ID             string
	DisplayName    string
	Version        string
	Trigger        string
	Events         []string
	Observers      bool
	Tools          []ToolInfo
	SettingsSchema json.RawMessage
	AccessMode     string
	Services       []protocol.ServiceDescriptor
	Since          time.Time
}

// Snapshots returns every online plugin in stable id order. Offline plugins
// disappear: the host keeps no history for them.
func (r *Runtime) Snapshots() []Snapshot {
	r.mu.RLock()
	result := make([]Snapshot, 0, len(r.sessions))
	for id, session := range r.sessions {
		manifest := session.PluginManifest()
		tools := make([]ToolInfo, 0, len(manifest.Tools))
		for _, tool := range manifest.Tools {
			tools = append(tools, ToolInfo{
				PluginID:    id,
				Name:        tool.Name,
				Description: tool.Description,
				InputSchema: tool.InputSchema,
			})
		}
		sortTools(tools)
		var schema json.RawMessage
		if manifest.Settings != nil {
			schema = manifest.Settings.Schema
		}
		result = append(result, Snapshot{
			ID:             id,
			DisplayName:    manifest.DisplayName,
			Version:        manifest.Version,
			Trigger:        manifest.Trigger,
			Events:         append([]string(nil), manifest.Events...),
			Observers:      declaresEvent(manifest, "message.created"),
			Tools:          tools,
			SettingsSchema: schema,
			AccessMode:     manifest.AccessMode(),
			Services:       append([]protocol.ServiceDescriptor(nil), manifest.Services...),
			Since:          r.since[id],
		})
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

// Manifest returns the live manifest for a plugin id.
func (r *Runtime) Manifest(id string) (protocol.Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	session, ok := r.sessions[id]
	if !ok {
		return protocol.Manifest{}, false
	}
	return session.PluginManifest(), true
}

// Deliver sends one dispatch view to the trigger owner and every observer. A
// plugin that is both receives both deliveries and deduplicates itself. Failures
// are logged, never returned: one plugin must not stop the rest.
func (r *Runtime) Deliver(ctx context.Context, delivery dispatch.Delivery) {
	invocation := protocol.Invocation{
		Kind:      protocol.InvocationKind(delivery.Kind),
		ChannelID: string(delivery.ChannelID),
		Conversation: protocol.Conversation{
			ChannelID: string(delivery.Conversation.ChannelID),
			ID:        delivery.Conversation.ID,
			ChatType:  string(delivery.Conversation.ChatType),
			Name:      delivery.Conversation.Name,
		},
		Message: protocol.MessageRef{
			ChannelID: string(delivery.ChannelID),
			ID:        delivery.ExternalID,
		},
		MessageID:       delivery.MessageID,
		Sender:          protocol.Actor{ChannelID: string(delivery.Sender.ChannelID), ID: delivery.Sender.ID, Name: delivery.Sender.Name},
		Body:            delivery.Body,
		Segments:        protocol.SegmentsToWire(delivery.Segments),
		Mentions:        protocol.ActorsToWire(delivery.Mentions),
		Trigger:         delivery.Trigger,
		Args:            delivery.Args,
		TriggeredPlugin: delivery.TriggeredPlugin,
		WakeReason:      delivery.WakeReason,
		ReceivedAt:      delivery.ReceivedAt,
	}
	if delivery.Quote != nil {
		quote := protocol.QuoteToWire(*delivery.Quote)
		invocation.Quote = &quote
	}

	// A message can wake one trigger and reach every observer. A plugin that
	// declares both receives two deliveries and deduplicates itself.
	type target struct {
		id   string
		kind dispatch.DeliveryKind
	}
	targets := make([]target, 0, 4)
	if delivery.TriggeredPlugin != "" {
		targets = append(targets, target{id: delivery.TriggeredPlugin, kind: dispatch.DeliveryTrigger})
	}
	for _, pluginID := range r.table.Observers("message.created") {
		targets = append(targets, target{id: pluginID, kind: dispatch.DeliveryObserver})
	}

	var wait sync.WaitGroup
	for _, entry := range targets {
		r.mu.RLock()
		session, ok := r.sessions[entry.id]
		r.mu.RUnlock()
		if !ok {
			continue
		}
		// The access list gates both trigger and observer deliveries. A failed
		// lookup fails closed: an unreachable database must not widen access.
		if r.store != nil {
			if !r.authorized(ctx, entry.id) {
				continue
			}
			allowed, err := r.store.PluginAccessAllows(ctx, entry.id, delivery.Conversation.ID)
			if err != nil {
				r.logger.Warn("plugin access check failed", "plugin", entry.id, "error", err)
				continue
			}
			if !allowed {
				r.logger.Debug("plugin access denied", "plugin", entry.id,
					"conversation", delivery.Conversation.ID, "kind", entry.kind)
				continue
			}
		}
		view := invocation
		view.Kind = protocol.InvocationKind(entry.kind)
		if entry.kind == dispatch.DeliveryObserver {
			view.Trigger = ""
			view.Args = ""
		}
		wait.Add(1)
		go func(id string, session extserver.PluginSession, view protocol.Invocation) {
			defer wait.Done()
			callCtx, cancel := context.WithTimeout(ctx, r.deliverTTL)
			defer cancel()
			result, err := session.Invoke(callCtx, view)
			if err != nil {
				r.logger.Warn("plugin invoke failed", "plugin", id,
					"message", delivery.ExternalID, "error", err)
				return
			}
			if result.Reply != nil {
				if err := r.sendReply(ctx, delivery, id, *result.Reply); err != nil {
					r.logger.Warn("plugin reply failed", "plugin", id,
						"message", delivery.ExternalID, "error", err)
				}
			}
		}(entry.id, session, view)
	}
	wait.Wait()
}

// DeliverRecall notifies only the plugins that subscribed to message.recalled.
// It is not a trigger path and carries no message body; a subscriber that needs
// the archived content calls history.get and checks the recalled flag.
func (r *Runtime) DeliverRecall(ctx context.Context, delivery dispatch.RecallDelivery) {
	targets := r.table.Observers("message.recalled")
	if len(targets) == 0 {
		return
	}
	view := protocol.Invocation{
		Kind:      protocol.InvokeRecall,
		ChannelID: string(delivery.ChannelID),
		Conversation: protocol.Conversation{
			ChannelID: string(delivery.Conversation.ChannelID),
			ID:        delivery.Conversation.ID,
			ChatType:  string(delivery.Conversation.ChatType),
			Name:      delivery.Conversation.Name,
		},
		Message: protocol.MessageRef{
			ChannelID: string(delivery.ChannelID),
			ID:        delivery.ExternalID,
		},
		MessageID: delivery.MessageID,
		Sender: protocol.Actor{
			ChannelID: string(delivery.Sender.ChannelID),
			ID:        delivery.Sender.ID,
			Name:      delivery.Sender.Name,
		},
		ReceivedAt: delivery.OccurredAt,
		Recall: &protocol.RecallNotice{
			Message: protocol.MessageRef{
				ChannelID: string(delivery.ChannelID),
				ID:        delivery.ExternalID,
			},
			Sender: protocol.Actor{
				ChannelID: string(delivery.Sender.ChannelID),
				ID:        delivery.Sender.ID,
				Name:      delivery.Sender.Name,
			},
			Operator: protocol.Actor{
				ChannelID: string(delivery.Operator.ChannelID),
				ID:        delivery.Operator.ID,
				Name:      delivery.Operator.Name,
			},
			Reason: delivery.Reason,
		},
	}
	var wait sync.WaitGroup
	for _, pluginID := range targets {
		r.mu.RLock()
		session, ok := r.sessions[pluginID]
		r.mu.RUnlock()
		if !ok {
			continue
		}
		if r.store != nil {
			if !r.authorized(ctx, pluginID) {
				continue
			}
			allowed, err := r.store.PluginAccessAllows(ctx, pluginID, delivery.Conversation.ID)
			if err != nil {
				r.logger.Warn("plugin recall access check failed", "plugin", pluginID, "error", err)
				continue
			}
			if !allowed {
				continue
			}
		}
		wait.Add(1)
		go func(id string, session extserver.PluginSession, view protocol.Invocation) {
			defer wait.Done()
			callCtx, cancel := context.WithTimeout(ctx, r.deliverTTL)
			defer cancel()
			result, err := session.Invoke(callCtx, view)
			if err != nil {
				r.logger.Warn("plugin recall invoke failed", "plugin", id,
					"message", view.Message.ID, "error", err)
				return
			}
			if result.Reply != nil {
				// Recall is notification-only. A reply here would let an
				// observer send messages without a wake or trigger; ignore it.
				r.logger.Debug("ignored recall reply", "plugin", id)
			}
		}(pluginID, session, view)
	}
	wait.Wait()
}

// sendReply turns a plugin's optional InvocationResult into one validated
// channel send. The plugin sees scoped identities; the adapter gets native ids.
func (r *Runtime) sendReply(ctx context.Context, delivery dispatch.Delivery, pluginID string, wire protocol.Outbound) error {
	outbound, err := protocol.OutboundFromWire(wire)
	if err != nil {
		return err
	}
	if outbound.Target.ChannelID == "" {
		outbound.Target.ChannelID = delivery.ChannelID
	}
	if outbound.Target.ChannelID != delivery.ChannelID {
		return fmt.Errorf("plugin reply targets channel %q, want %q",
			outbound.Target.ChannelID, delivery.ChannelID)
	}
	if outbound.Target.ID == "" {
		outbound.Target = delivery.Conversation
	}
	if outbound.Target.ChatType == "" {
		outbound.Target.ChatType = delivery.Conversation.ChatType
	}
	target := outbound.Target
	unscopeOutbound(delivery.ChannelID, &outbound)
	receipt, err := r.hub.Send(ctx, delivery.ChannelID, outbound)
	if err != nil {
		return err
	}
	r.persistReceipt(ctx, target, outbound, receipt)
	_ = r.store.AddAudit(ctx, "plugin:"+pluginID, "message.send", target.ID, "")
	return nil
}

// persistReceipt stores one host row per platform message the adapter reports.
// A send that produced no message ids has nothing to archive and is skipped.
func (r *Runtime) persistReceipt(ctx context.Context, target channel.Conversation,
	outbound channel.Outbound, receipt channel.Receipt) {
	if len(receipt.Messages) == 0 {
		return
	}
	var account channel.Account
	if r.status != nil {
		account, _ = r.status.Account(target.ChannelID)
	}
	senderID := ""
	if account.ID != "" {
		senderID = string(target.ChannelID) + "/" + account.ID
	}
	timestamp := receipt.SentAt
	if timestamp.IsZero() {
		timestamp = time.Now()
	}
	body := ""
	for _, segment := range outbound.Segments {
		if segment.Type == channel.SegmentText {
			body += segment.Text
		}
	}
	segmentsJSON, _ := json.Marshal(outbound.Segments)
	for index, ref := range receipt.Messages {
		restoreData := ref.RestoreData
		if len(restoreData) == 0 && index == 0 {
			// Older adapters report only the primary message's restore data at
			// receipt level. It belongs to the first platform message.
			restoreData = receipt.RestoreData
		}
		message := domain.Message{
			ChannelID:      string(target.ChannelID),
			ExternalID:     ref.ID,
			ConversationID: target.ID,
			ChatType:       string(target.ChatType),
			RoomID:         groupRoom(target),
			SenderID:       senderID,
			SenderName:     account.Name,
			Direction:      domain.DirectionOutbound,
			Kind:           "chat",
			MessageType:    outboundMessageType(outbound.Segments),
			Body:           body,
			AIText:         body,
			SegmentsJSON:   string(segmentsJSON),
			RestoreData:    string(restoreData),
			Timestamp:      timestamp,
			SendResult:     string(receipt.Outcome),
		}
		if index > 0 && message.Body == "" {
			// Mixed sends may split into media-only messages; the segments column
			// still carries the content for history readers.
			message.MessageType = "mixed"
		}
		if _, _, err := r.store.SaveMessage(ctx, message); err != nil {
			r.logger.Warn("persist sent message", "channel", target.ChannelID,
				"external", ref.ID, "error", err)
		}
	}
}

func groupRoom(target channel.Conversation) string {
	if target.ChatType == channel.ChatGroup {
		return target.ID
	}
	return ""
}

func outboundMessageType(segments []channel.Segment) string {
	seen := ""
	mixed := false
	for _, segment := range segments {
		value := string(segment.Type)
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

// unscopeOutbound removes the host's <channelId>/ prefix from every identity an
// adapter must receive natively. It is idempotent and safe for empty values.
func unscopeOutbound(id channel.ChannelID, outbound *channel.Outbound) {
	prefix := string(id) + "/"
	strip := func(value string) string {
		if strings.HasPrefix(value, prefix) {
			return strings.TrimPrefix(value, prefix)
		}
		return value
	}
	outbound.Target.ID = strip(outbound.Target.ID)
	for index := range outbound.Mentions {
		outbound.Mentions[index] = strip(outbound.Mentions[index])
	}
	if outbound.ReplyTo != nil {
		outbound.ReplyTo.ID = strip(outbound.ReplyTo.ID)
	}
}

// CallTool invokes one plugin tool. qualified is "<pluginId>.<toolName>".
// caller is used only for audit and must have tools.call permission when it is
// not empty (host-internal calls pass an empty caller).
func (r *Runtime) CallTool(ctx context.Context, caller, qualified string, arguments json.RawMessage) (protocol.ToolResult, error) {
	pluginID, toolName := r.splitQualified(strings.TrimSpace(qualified))
	if pluginID == "" || toolName == "" {
		return protocol.ToolResult{}, fmt.Errorf("%w: tool name must be <plugin>.<tool>", channel.ErrUnsupported)
	}
	return r.CallToolFor(ctx, caller, pluginID, toolName, arguments)
}

// CallToolFor invokes one plugin tool by explicit plugin id and tool name. It
// is the unambiguous form behind the admin invoke endpoint, where both halves
// arrive separately and a dotted tool name must not be re-parsed as a plugin
// prefix. CallTool is the qualified-name form plugins use.
func (r *Runtime) CallToolFor(ctx context.Context, caller, pluginID, toolName string, arguments json.RawMessage) (protocol.ToolResult, error) {
	result, descriptor, err := r.invokeTool(ctx, pluginID, toolName, arguments)
	status := "ok"
	if err != nil {
		status = "error"
	}
	_ = r.store.AddAudit(ctx, caller, "tool.call", pluginID+"."+toolName,
		status+" schema="+string(descriptor.InputSchema))
	return result, err
}

// invokeTool runs one declared tool after the online check and JSON Schema
// validation. It writes no audit row: CallToolFor (admin path) and toolsCall
// (plugin-to-plugin path) record different detail.
func (r *Runtime) invokeTool(ctx context.Context, pluginID, toolName string,
	arguments json.RawMessage) (protocol.ToolResult, protocol.ToolDescriptor, error) {
	pluginID = strings.TrimSpace(pluginID)
	toolName = strings.TrimSpace(toolName)
	if pluginID == "" || toolName == "" {
		return protocol.ToolResult{}, protocol.ToolDescriptor{},
			fmt.Errorf("%w: plugin id and tool name are required", channel.ErrUnsupported)
	}
	arguments = normalizeJSON(arguments)
	r.mu.RLock()
	session, online := r.sessions[pluginID]
	tools := r.tools[pluginID]
	r.mu.RUnlock()
	if !online {
		return protocol.ToolResult{}, protocol.ToolDescriptor{},
			fmt.Errorf("%w: plugin %q is not online", channel.ErrUnavailable, pluginID)
	}
	descriptor, declared := tools[toolName]
	if !declared {
		return protocol.ToolResult{}, protocol.ToolDescriptor{},
			fmt.Errorf("%w: plugin %q has no tool %q", channel.ErrNotFound, pluginID, toolName)
	}
	if err := jsonschema.Validate(descriptor.InputSchema, arguments); err != nil {
		return protocol.ToolResult{}, descriptor,
			fmt.Errorf("%w: tool %s arguments: %v", channel.ErrInvalid, toolName, err)
	}
	callCtx, cancel := context.WithTimeout(ctx, r.deliverTTL)
	defer cancel()
	result, err := session.RunTool(callCtx, toolName, arguments)
	return result, descriptor, err
}

// splitQualified resolves "<pluginId>.<toolName>". Manifest ids and tool names
// may both contain dots, so a plain first-dot split is wrong: "tool.box.lookup"
// is plugin "tool.box" with tool "lookup", not plugin "tool". The longest
// online plugin id whose remainder is one of its declared tools wins; when no
// tool is declared, the longest online plugin prefix is used so the caller
// still gets a precise not-found error; otherwise the first dot is the last
// resort (an unknown plugin id, which reports unavailable as before).
func (r *Runtime) splitQualified(qualified string) (pluginID, toolName string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	declaredID, declaredTool := "", ""
	onlineID, onlineTool := "", ""
	for id, tools := range r.tools {
		prefix := id + "."
		if !strings.HasPrefix(qualified, prefix) {
			continue
		}
		rest := strings.TrimPrefix(qualified, prefix)
		if rest == "" {
			continue
		}
		if len(id) > len(onlineID) {
			onlineID, onlineTool = id, rest
		}
		if _, declared := tools[rest]; declared && len(id) > len(declaredID) {
			declaredID, declaredTool = id, rest
		}
	}
	if declaredID != "" {
		return declaredID, declaredTool
	}
	if onlineID != "" {
		return onlineID, onlineTool
	}
	pluginID, toolName, _ = strings.Cut(qualified, ".")
	return pluginID, toolName
}

// ListTools returns every online plugin's declared tools. Exclude is removed
// from the listing, which is what tools.list does for the caller's own tools.
// The returned map is keyed "<plugin>.<tool>".
func (r *Runtime) ListTools(exclude string) []ToolInfo {
	r.mu.RLock()
	result := make([]ToolInfo, 0, len(r.tools))
	for pluginID, tools := range r.tools {
		if pluginID == exclude {
			continue
		}
		for name, descriptor := range tools {
			result = append(result, ToolInfo{
				PluginID:    pluginID,
				Name:        name,
				Description: descriptor.Description,
				InputSchema: descriptor.InputSchema,
			})
		}
	}
	r.mu.RUnlock()
	sortTools(result)
	return result
}

// ToolInfo is one listed tool.
type ToolInfo struct {
	PluginID    string          `json:"pluginId"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

func normalizeJSON(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage(`{}`)
	}
	return value
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func sortTools(values []ToolInfo) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0; j-- {
			left := values[j-1].PluginID + "." + values[j-1].Name
			right := values[j].PluginID + "." + values[j].Name
			if left <= right {
				break
			}
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
