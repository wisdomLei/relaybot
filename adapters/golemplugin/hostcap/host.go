// Package hostcap implements the SDK host capability interfaces for a single
// plugin instance. Every Host is bound to one plugin ID, so messages sent by a
// plugin are attributed correctly and cross-plugin calls can be authorized.
package hostcap

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/chatroom"
	"github.com/golemwx/sdk/contact"
	"github.com/golemwx/sdk/event"
	"github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"
	"github.com/golemwx/sdk/session"

	"relaybot/internal/channelops"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/store"
)

// CapabilityRouter dispatches cross-plugin capability calls.
type CapabilityRouter interface {
	CallFrom(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error)
}

// legacyChannelID is the adapter that owns this legacy plugin ABI. The
// platform stores channel identity explicitly; the ABI itself is still
// WeChat-shaped.
const legacyChannelID = "wechat"

type Options struct {
	PluginID string
	Store    *store.Store
	Backend  channelops.Backend
	Router   CapabilityRouter
	Logger   *slog.Logger
	// Quotes optionally makes the plugin's first text reply quote the message
	// that triggered the current command.
	Quotes *channelops.QuoteGate
}

// New builds a plugin.Host bound to one plugin ID.
func New(options Options) *plugin.Host {
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	return plugin.NewHost(
		&accountClient{backend: options.Backend},
		&messageClient{pluginID: options.PluginID, store: options.Store, backend: options.Backend, logger: options.Logger, quotes: options.Quotes},
		&contactClient{store: options.Store, backend: options.Backend},
		&roomClient{store: options.Store},
		NewSessions(),
		&callerClient{pluginID: options.PluginID, router: options.Router},
		nil,
	)
}

// ConfigClient persists a plugin's own TOML config in the control database.
type ConfigClient struct {
	Store    *store.Store
	PluginID string
}

func (c *ConfigClient) Read(ctx context.Context) ([]byte, error) {
	value, ok, err := c.Store.PluginConfig(ctx, c.PluginID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return []byte{}, nil
	}
	return value, nil
}

func (c *ConfigClient) Save(ctx context.Context, value []byte) error {
	if len(value) == 0 {
		return sdk.NewError(sdk.CategoryInvalidArgument, "plugin.config", "config is empty")
	}
	return c.Store.SetPluginConfig(ctx, c.PluginID, value)
}

type accountClient struct{ backend channelops.Backend }

func (c *accountClient) Current(ctx context.Context) (*sdk.Account, error) {
	if c.backend == nil {
		return nil, sdk.NewError(sdk.CategoryUnavailable, "account.current", "channel backend is unavailable")
	}
	account, err := c.backend.LoginStatus(ctx)
	if err != nil {
		return nil, mapBackendError("account.current", err)
	}
	return &sdk.Account{
		Username: account.ID,
		Nickname: account.Name,
		Online:   account.Online,
	}, nil
}

type messageClient struct {
	pluginID string
	store    *store.Store
	backend  channelops.Backend
	logger   *slog.Logger
	quotes   *channelops.QuoteGate
}

func (c *messageClient) SendText(ctx context.Context, target, text string, mentions []string) (*message.SendResult, error) {
	if strings.TrimSpace(target) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_text", "target is empty")
	}
	if strings.TrimSpace(text) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_text", "text is empty")
	}
	if c.backend == nil {
		return nil, sdk.NewError(sdk.CategoryUnavailable, "messages.send_text", "channel backend is unavailable")
	}
	var receipt channelops.Receipt
	var err error
	if refer, ok := c.quotes.Take(c.pluginID, target); ok && refer.NewID != 0 && len(mentions) == 0 {
		receipt, err = c.backend.SendQuote(ctx, target, text, refer)
	} else {
		receipt, err = c.backend.SendText(ctx, target, text, mentions)
	}
	if err != nil {
		return nil, mapBackendError("messages.send_text", err)
	}
	account, _ := c.backend.LoginStatus(ctx)
	now := time.Now()
	if !receipt.CreatedAt.IsZero() {
		now = receipt.CreatedAt
	}
	key := outboundKey(target, receipt, now)
	if c.store != nil {
		chatType := domainChatType(c.targetInfo(target).ChatType)
		_, _, saveErr := c.store.SaveMessage(ctx, domain.Message{
			ChannelID:      legacyChannelID,
			ExternalID:     key,
			ConversationID: target,
			ChatType:       chatType,
			RoomID:         roomID(chatType, target),
			SenderID:       account.ID,
			SenderName:     account.Name,
			Direction:      domain.DirectionOutbound,
			Kind:           "chat",
			MessageType:    "text",
			Body:           text,
			SendResult:     fmt.Sprintf("sent id=%d new_id=%d client_id=%s", receipt.ID, receipt.NewID, receipt.ClientID),
			Timestamp:      now,
		})
		if saveErr != nil {
			c.logger.Warn("failed to persist outbound message", "plugin_id", c.pluginID, "error", saveErr)
		}
	}
	result := &message.SendResult{
		ID:       receipt.ID,
		NewID:    receipt.NewID,
		ClientID: receipt.ClientID,
		Sender: contact.Contact{
			Username: account.ID,
			Nickname: account.Name,
			Kind:     contact.KindSelf,
		},
		Receiver: contact.Contact{Username: target, Kind: contact.Kind(c.targetInfo(target).Kind)},
		Type:     message.TypeText,
		Outcome:  sdk.OutcomeSucceeded,
	}
	if !receipt.CreatedAt.IsZero() {
		created := receipt.CreatedAt
		result.CreatedAt = &created
	}
	if !receipt.ServerTime.IsZero() {
		server := receipt.ServerTime
		result.ServerTime = &server
	}
	return result, nil
}

func (c *messageClient) SendApp(context.Context, string, message.App) (*message.SendResult, error) {
	return nil, sdk.NewError(sdk.CategoryUnimplemented, "messages.send_app", "app messages are not supported by this host")
}

func (c *messageClient) SendMedia(ctx context.Context, target string, upload message.Upload) (*message.SendResult, error) {
	if strings.TrimSpace(target) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "target is empty")
	}
	if upload.Type != message.TypeImage {
		return nil, sdk.NewError(sdk.CategoryUnimplemented, "messages.send_media", "only image uploads are supported by this host")
	}
	if upload.Reader == nil {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "upload reader is missing")
	}
	if upload.Size > channelops.MaxImageBytes {
		return nil, sdk.NewError(sdk.CategoryResourceExhausted, "messages.send_media", "image is too large")
	}
	data, err := io.ReadAll(io.LimitReader(upload.Reader, channelops.MaxImageBytes+1))
	if err != nil {
		return nil, sdk.NewError(sdk.CategoryInternal, "messages.send_media", "read image failed")
	}
	if len(data) == 0 {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "image is empty")
	}
	if len(data) > channelops.MaxImageBytes {
		return nil, sdk.NewError(sdk.CategoryResourceExhausted, "messages.send_media", "image is too large")
	}
	if upload.Size > 0 && int64(len(data)) != upload.Size {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "image size does not match the declared size")
	}
	if contentType := http.DetectContentType(data); !strings.HasPrefix(contentType, "image/") {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "messages.send_media", "upload is not an image")
	}
	if c.backend == nil {
		return nil, sdk.NewError(sdk.CategoryUnavailable, "messages.send_media", "channel backend is unavailable")
	}
	name := strings.TrimSpace(upload.Name)
	if name == "" {
		name = "image.png"
	}
	receipt, err := c.backend.SendImage(ctx, target, data, name)
	if err != nil {
		return nil, mapBackendError("messages.send_media", err)
	}
	account, _ := c.backend.LoginStatus(ctx)
	now := time.Now()
	if !receipt.CreatedAt.IsZero() {
		now = receipt.CreatedAt
	}
	if c.store != nil {
		chatType := domainChatType(c.targetInfo(target).ChatType)
		_, _, saveErr := c.store.SaveMessage(ctx, domain.Message{
			ChannelID:      legacyChannelID,
			ExternalID:     outboundKey(target, receipt, now),
			ConversationID: target,
			ChatType:       chatType,
			RoomID:         roomID(chatType, target),
			SenderID:       account.ID,
			SenderName:     account.Name,
			Direction:      domain.DirectionOutbound,
			Kind:           "chat",
			MessageType:    "image",
			Body:           "[图片] " + name,
			SendResult:     fmt.Sprintf("sent id=%d new_id=%d client_id=%s", receipt.ID, receipt.NewID, receipt.ClientID),
			Timestamp:      now,
		})
		if saveErr != nil {
			c.logger.Warn("failed to persist outbound image", "plugin_id", c.pluginID, "error", saveErr)
		}
	}
	result := &message.SendResult{
		ID:       receipt.ID,
		NewID:    receipt.NewID,
		ClientID: receipt.ClientID,
		Sender: contact.Contact{
			Username: account.ID,
			Nickname: account.Name,
			Kind:     contact.KindSelf,
		},
		Receiver: contact.Contact{Username: target, Kind: contact.Kind(c.targetInfo(target).Kind)},
		Type:     message.TypeImage,
		Outcome:  sdk.OutcomeSucceeded,
	}
	if !receipt.CreatedAt.IsZero() {
		created := receipt.CreatedAt
		result.CreatedAt = &created
	}
	if !receipt.ServerTime.IsZero() {
		server := receipt.ServerTime
		result.ServerTime = &server
	}
	return result, nil
}

func (c *messageClient) Forward(context.Context, string, message.Message) (*message.SendResult, error) {
	return nil, sdk.NewError(sdk.CategoryUnimplemented, "messages.forward", "forwarding is not supported by this host")
}

func (c *messageClient) Revoke(context.Context, message.SendResult) error {
	return sdk.NewError(sdk.CategoryUnimplemented, "messages.revoke", "revoke is not supported by this host")
}

// Download returns the image bytes referenced by a message. The host only
// extracts neutral fields from the SDK message; the adapter parses platform
// payloads and chooses between a direct URL and a platform download.
func (c *messageClient) Download(ctx context.Context, source message.Message) (io.ReadCloser, error) {
	if c.backend == nil {
		return nil, sdk.NewError(sdk.CategoryUnavailable, "messages.download", "channel backend is unavailable")
	}
	request := channelops.ImageRequest{
		Raw: source.Raw, ID: source.ID,
		IsImage: source.Type == message.TypeImage,
	}
	if typed := source.Image(); typed != nil {
		request.URL = typed.URL
		request.Size = typed.Size
		request.MD5 = typed.MD5
		request.Key = typed.Key
	}
	request.Sender = source.Sender.Username
	if source.Member != nil {
		request.Sender = firstNonEmptyString(source.Member.Username, request.Sender)
	}
	data, err := c.backend.DownloadImage(ctx, request)
	if err != nil {
		return nil, mapBackendError("messages.download", err)
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

type contactClient struct {
	store   *store.Store
	backend channelops.Backend
}

func (c *contactClient) Find(ctx context.Context, selector contact.Selector) (*contact.Contact, error) {
	if _, _, err := selector.Split(); err != nil {
		return nil, err
	}
	found, ok, err := c.store.FindContact(ctx, string(selector))
	if err != nil {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "contacts.find", "selector is invalid")
	}
	if !ok {
		return nil, sdk.NewError(sdk.CategoryNotFound, "contacts.find", "contact not found")
	}
	return &contact.Contact{
		Username: found.Username,
		Nickname: found.DisplayName,
		Remark:   found.Remark,
		Kind:     contact.Kind(describeTarget(c.backend, found.Username).Kind),
	}, nil
}

type roomClient struct{ store *store.Store }

func (c *roomClient) Get(ctx context.Context, username string) (*chatroom.Chatroom, error) {
	name, _, ok, err := c.store.Contact(ctx, username)
	if err != nil {
		return nil, sdk.NewError(sdk.CategoryInternal, "chatrooms.get", "contact lookup failed")
	}
	if !ok {
		return nil, sdk.NewError(sdk.CategoryNotFound, "chatrooms.get", "chatroom not found")
	}
	return &chatroom.Chatroom{Username: username, Name: name}, nil
}

func (c *roomClient) Members(ctx context.Context, username string) ([]chatroom.Member, error) {
	members, err := c.store.ListRoomMembers(ctx, username)
	if err != nil {
		return nil, sdk.NewError(sdk.CategoryInternal, "chatrooms.members", "member lookup failed")
	}
	result := make([]chatroom.Member, 0, len(members))
	for _, member := range members {
		result = append(result, chatroom.Member{
			Username: member.ID, Chatroom: username, DisplayName: member.Name,
		})
	}
	return result, nil
}

// Sessions keeps short-lived in-memory leases. Leases are intentionally not
// persisted: the SDK contract treats them as runtime capability tokens.
type Sessions struct {
	mu     sync.Mutex
	next   int64
	leases map[string]session.Lease
}

func NewSessions() *Sessions { return &Sessions{leases: make(map[string]session.Lease)} }

const (
	defaultLease = 10 * time.Minute
	maxLease     = time.Hour
)

func (s *Sessions) Acquire(ctx context.Context, target string, topics []event.Topic) (*session.Lease, error) {
	if strings.TrimSpace(target) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "sessions.acquire", "target is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked()
	s.next++
	lease := session.Lease{
		ID:        fmt.Sprintf("lease-%d", s.next),
		Target:    target,
		Topics:    append([]event.Topic(nil), topics...),
		ExpiresAt: time.Now().Add(defaultLease),
	}
	s.leases[lease.ID] = lease
	copy := lease
	return &copy, nil
}

func (s *Sessions) Renew(ctx context.Context, leaseID string, ttl time.Duration) (*session.Lease, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lease, ok := s.leases[leaseID]
	if !ok || time.Now().After(lease.ExpiresAt) {
		delete(s.leases, leaseID)
		return nil, sdk.NewError(sdk.CategoryNotFound, "sessions.renew", "lease not found")
	}
	if ttl <= 0 {
		ttl = defaultLease
	}
	if ttl > maxLease {
		ttl = maxLease
	}
	lease.ExpiresAt = time.Now().Add(ttl)
	s.leases[leaseID] = lease
	copy := lease
	return &copy, nil
}

func (s *Sessions) Release(ctx context.Context, leaseID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.leases[leaseID]; !ok {
		return sdk.NewError(sdk.CategoryNotFound, "sessions.release", "lease not found")
	}
	delete(s.leases, leaseID)
	return nil
}

func (s *Sessions) sweepLocked() {
	now := time.Now()
	for id, lease := range s.leases {
		if now.After(lease.ExpiresAt) {
			delete(s.leases, id)
		}
	}
}

type callerClient struct {
	pluginID string
	router   CapabilityRouter
}

func (c *callerClient) Call(ctx context.Context, request capability.Request) (*capability.Result, error) {
	if c.router == nil {
		return nil, sdk.NewError(sdk.CategoryUnimplemented, "capability.call", "cross-plugin calls are disabled")
	}
	if strings.TrimSpace(request.Name) == "" {
		return nil, sdk.NewError(sdk.CategoryInvalidArgument, "capability.call", "capability name is empty")
	}
	result, err := c.router.CallFrom(ctx, c.pluginID, pluginabi.CapabilityRequest{
		Name: request.Name, ContentType: request.ContentType, Payload: request.Payload,
	})
	if err != nil {
		return nil, sdkError(err)
	}
	return &capability.Result{ContentType: result.ContentType, Payload: result.Payload}, nil
}

// sdkError converts a platform business error to the SDK error the plugin
// runtime understands. Unknown errors stay internal.
func sdkError(err error) error {
	var business *pluginabi.Error
	if errors.As(err, &business) && business != nil {
		return &sdk.Error{
			Category:   sdk.Category(business.Category),
			Operation:  business.Operation,
			Outcome:    sdk.WriteOutcome(business.Outcome),
			Reason:     business.Reason,
			RetryAfter: business.RetryAfter,
		}
	}
	return err
}

func roomID(chatType, target string) string {
	if chatType == domain.ChatGroup {
		return target
	}
	return ""
}

func (c *messageClient) targetInfo(target string) channelops.TargetInfo {
	return describeTarget(c.backend, target)
}

func describeTarget(backend channelops.Backend, target string) channelops.TargetInfo {
	if backend == nil {
		return channelops.TargetInfo{ChatType: channelops.ChatPrivate, Kind: channelops.ContactPersonal}
	}
	return backend.DescribeTarget(target)
}

func domainChatType(chatType string) string {
	if chatType == channelops.ChatGroup {
		return domain.ChatGroup
	}
	return domain.ChatPrivate
}

func outboundKey(target string, receipt channelops.Receipt, at time.Time) string {
	switch {
	case receipt.ClientID != "":
		return "out:" + target + ":" + receipt.ClientID
	case receipt.NewID != 0:
		return "out:" + target + ":" + strconv.FormatUint(receipt.NewID, 10)
	case receipt.ID != 0:
		return "out:" + target + ":" + strconv.FormatUint(receipt.ID, 10)
	default:
		return fmt.Sprintf("out:%s:%d", target, at.UnixNano())
	}
}

func mapBackendError(operation string, err error) error {
	if err == nil {
		return nil
	}
	var failure *channelops.Error
	if errors.As(err, &failure) {
		switch {
		case failure.OutcomeUnknown:
			return &sdk.Error{
				Category: sdk.CategoryUnavailable, Operation: operation,
				Outcome: sdk.OutcomeUnknown, Reason: backendReason(failure, "channel send outcome is unknown"),
			}
		case failure.NotLoggedIn:
			return &sdk.Error{
				Category: sdk.CategoryFailedPrecondition, Operation: operation,
				Outcome: sdk.OutcomeFailed, Reason: backendReason(failure, "account is not logged in"),
			}
		case failure.Kind == channelops.NotFound:
			return sdk.NewError(sdk.CategoryNotFound, operation, backendReason(failure, "not found"))
		case failure.Kind == channelops.InvalidArgument:
			return sdk.NewError(sdk.CategoryInvalidArgument, operation, backendReason(failure, "invalid argument"))
		}
		return &sdk.Error{
			Category: sdk.CategoryUnavailable, Operation: operation,
			Outcome: sdk.OutcomeFailed, Reason: backendReason(failure, "channel is unavailable"),
		}
	}
	return &sdk.Error{
		Category: sdk.CategoryUnavailable, Operation: operation,
		Outcome: sdk.OutcomeFailed, Reason: "channel is unavailable",
	}
}

func backendReason(err error, fallback string) string {
	if err != nil {
		if text := strings.TrimSpace(err.Error()); text != "" {
			return text
		}
	}
	return fallback
}
