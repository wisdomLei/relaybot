package channelhub

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// maxPassthroughBytes bounds platform-specific payloads. The host never parses
// them, so this is the only place it can protect itself.
const maxPassthroughBytes = 64 << 10

// Go: 适配器不会写 `implements Sender`——Go 的接口是隐式满足的：只要
// wechat.Adapter 有 ID/Capabilities/Send 这三个方法，就能传进 channelhub.New。
// 好处是适配器不需要 import 这个包，坏处是编译错误只在赋值处出现，
// 所以 New 的参数类型就是“契约检查点”。
type Sender interface {
	ID() channel.ChannelID
	Capabilities() channel.Capabilities
	Send(context.Context, channel.Outbound) (channel.Receipt, error)
}

// Recaller is optional. An adapter that only receives messages must not pretend
// to support recall.
//
// Go: 这是“可选能力接口”惯用法：把 Recall 放进单独的接口，Hub 在运行时用
// `sender.(Recaller)` 做类型断言；不支持的适配器完全不用实现空方法。
type Recaller interface {
	Recall(context.Context, channel.RecallRequest) error
}

// Hub 是渠道注册表：ChannelID → Sender。适配器可以在运行时注册和注销，
// 所以读写都要经过 RWMutex；调用适配器时先取出 Sender 再释放锁，避免把
// 网络请求、SSE 等慢操作放进临界区。
//
// 同一个 ChannelID 后注册的 Sender 会替换旧的（重连的正常路径）。注销时按
// Sender 身份判断，旧会话的延迟回收不会误删已经接管的新 Sender。
type Hub struct {
	mu      sync.RWMutex
	senders map[channel.ChannelID]Sender
}

func New(senders ...Sender) (*Hub, error) {
	hub := &Hub{senders: make(map[channel.ChannelID]Sender, len(senders))}
	for _, sender := range senders {
		if sender == nil || strings.TrimSpace(string(sender.ID())) == "" {
			return nil, errors.New("channelhub: sender has no channel id")
		}
		if _, exists := hub.senders[sender.ID()]; exists {
			return nil, fmt.Errorf("channelhub: duplicate channel %q", sender.ID())
		}
		hub.senders[sender.ID()] = sender
	}
	return hub, nil
}

// Register adds or replaces a channel sender. Replacement is deliberate: an
// adapter process that reconnects registers the same ChannelID again, and the
// host must keep routing to the live session.
func (h *Hub) Register(sender Sender) error {
	if h == nil {
		return errors.New("channelhub: hub is not initialized")
	}
	if sender == nil || strings.TrimSpace(string(sender.ID())) == "" {
		return errors.New("channelhub: sender has no channel id")
	}
	h.mu.Lock()
	h.senders[sender.ID()] = sender
	h.mu.Unlock()
	return nil
}

// Unregister removes a sender only if it is still the registered owner of its
// channel. A replaced session closes after the new one has registered, so an
// unconditional delete here would take the new channel down with it.
func (h *Hub) Unregister(sender Sender) {
	if h == nil || sender == nil {
		return
	}
	h.mu.Lock()
	if sameSender(h.senders[sender.ID()], sender) {
		delete(h.senders, sender.ID())
	}
	h.mu.Unlock()
}

// Lookup returns the sender currently registered for a channel.
func (h *Hub) Lookup(id channel.ChannelID) (Sender, bool) {
	if h == nil {
		return nil, false
	}
	h.mu.RLock()
	sender, ok := h.senders[id]
	h.mu.RUnlock()
	return sender, ok
}

// IDs returns the registered channel identifiers in stable order. It is used
// by health endpoints and the console; it is not a hot path.
func (h *Hub) IDs() []channel.ChannelID {
	if h == nil {
		return nil
	}
	h.mu.RLock()
	ids := make([]channel.ChannelID, 0, len(h.senders))
	for id := range h.senders {
		ids = append(ids, id)
	}
	h.mu.RUnlock()
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// sameSender compares two interface values without panicking on dynamic types
// that are not comparable (for example a struct with a slice field). Sender
// implementations are normally pointers, in which case this is a plain
// identity check.
func sameSender(left, right Sender) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	leftType, rightType := reflect.TypeOf(left), reflect.TypeOf(right)
	if leftType != rightType || !leftType.Comparable() {
		return false
	}
	return left == right
}

func (h *Hub) Send(ctx context.Context, id channel.ChannelID, request channel.Outbound) (channel.Receipt, error) {
	if h == nil {
		return channel.Receipt{}, fmt.Errorf("%w: channelhub is not initialized", channel.ErrUnavailable)
	}
	sender, ok := h.Lookup(id)
	if !ok {
		return channel.Receipt{}, fmt.Errorf("%w: channel %q", channel.ErrUnavailable, id)
	}
	if err := ValidateOutbound(id, request, sender.Capabilities()); err != nil {
		return channel.Receipt{}, err
	}
	receipt, err := sender.Send(ctx, request)
	if err != nil {
		return receipt, err
	}
	if receipt.Outcome == "" {
		receipt.Outcome = channel.OutcomeSucceeded
	}
	for index := range receipt.Messages {
		if receipt.Messages[index].ChannelID == "" {
			receipt.Messages[index].ChannelID = id
		}
		if receipt.Messages[index].ChannelID != id {
			return receipt, fmt.Errorf("channelhub: receipt belongs to channel %q, want %q",
				receipt.Messages[index].ChannelID, id)
		}
	}
	return receipt, nil
}

func (h *Hub) Recall(ctx context.Context, id channel.ChannelID, request channel.RecallRequest) error {
	if h == nil {
		return fmt.Errorf("%w: channelhub is not initialized", channel.ErrUnavailable)
	}
	sender, ok := h.Lookup(id)
	if !ok {
		return fmt.Errorf("%w: channel %q", channel.ErrUnavailable, id)
	}
	if !usable(sender.Capabilities().Session.RecallOwn) {
		return fmt.Errorf("%w: recall on %s", channel.ErrUnsupported, id)
	}
	if request.Target.ChannelID != id || request.Message.ChannelID != id {
		return errors.New("channelhub: recall target belongs to another channel")
	}
	if strings.TrimSpace(request.Target.ID) == "" || strings.TrimSpace(request.Message.ID) == "" {
		return errors.New("channelhub: recall target or message is empty")
	}
	recaller, ok := sender.(Recaller)
	if !ok {
		return fmt.Errorf("%w: recall on %s", channel.ErrUnsupported, id)
	}
	return recaller.Recall(ctx, request)
}

// Manage dispatches a group moderation request. Validation happens against the
// declared capability matrix before the optional Manager is called, so an
// adapter never has to defend against requests it did not advertise.
func (h *Hub) Manage(ctx context.Context, id channel.ChannelID, request channel.ManageRequest) (channel.ManageResult, error) {
	if h == nil {
		return channel.ManageResult{}, fmt.Errorf("%w: channelhub is not initialized", channel.ErrUnavailable)
	}
	sender, ok := h.Lookup(id)
	if !ok {
		return channel.ManageResult{}, fmt.Errorf("%w: channel %q", channel.ErrUnavailable, id)
	}
	if err := ValidateManage(id, request, sender.Capabilities()); err != nil {
		return channel.ManageResult{}, err
	}
	manager, ok := sender.(channel.Manager)
	if !ok {
		return channel.ManageResult{}, fmt.Errorf("%w: manage on %s", channel.ErrUnsupported, id)
	}
	return manager.Manage(ctx, request)
}

// ValidateManage applies the group management matrix. All management actions
// target a group; there is no private-chat equivalent.
func ValidateManage(id channel.ChannelID, request channel.ManageRequest, capabilities channel.Capabilities) error {
	if id == "" || request.Target.ChannelID != id {
		return errors.New("channelhub: manage target belongs to another channel")
	}
	if strings.TrimSpace(request.Target.ID) == "" {
		return errors.New("channelhub: manage target is empty")
	}
	if request.Target.ChatType != channel.ChatGroup {
		return errors.New("channelhub: group management requires a group conversation")
	}
	capability, name, ok := manageCapability(request.Action, capabilities)
	if !ok {
		return fmt.Errorf("%w: unknown manage action %q", channel.ErrUnsupported, request.Action)
	}
	if !usable(capability) {
		return unsupported(name, capability)
	}
	if err := checkChatTypes(name, capability, request.Target.ChatType); err != nil {
		return err
	}

	for _, member := range request.Members {
		if strings.TrimSpace(member) == "" {
			return fmt.Errorf("channelhub: %s has an empty member", name)
		}
	}
	switch request.Action {
	case channel.ManageInvite, channel.ManageRemove, channel.ManageMute, channel.ManageUnmute,
		channel.ManageSetAdmin, channel.ManageRemoveAdmin:
		if len(request.Members) == 0 {
			return fmt.Errorf("channelhub: %s requires at least one member", name)
		}
	case channel.ManageAnnounce, channel.ManageRename:
		if strings.TrimSpace(request.Text) == "" {
			return fmt.Errorf("channelhub: %s requires text", name)
		}
	}
	// Zero duration means "permanent" for mute, so only negatives are invalid.
	if request.Duration < 0 {
		return errors.New("channelhub: duration must not be negative")
	}
	if limit := capability.Constraints; limit != nil && limit.MaxTargets > 0 && len(request.Members) > limit.MaxTargets {
		return fmt.Errorf("%w: %s allows at most %d members per call",
			channel.ErrUnsupported, name, limit.MaxTargets)
	}
	return nil
}

func manageCapability(action channel.ManageAction, capabilities channel.Capabilities) (channel.Capability, string, bool) {
	manage := capabilities.Manage
	switch action {
	case channel.ManageInvite:
		return manage.Invite, "manage.invite", true
	case channel.ManageRemove:
		return manage.Remove, "manage.remove", true
	case channel.ManageMute:
		return manage.Mute, "manage.mute", true
	case channel.ManageUnmute:
		return manage.Unmute, "manage.unmute", true
	case channel.ManageMuteAll:
		return manage.MuteAll, "manage.muteAll", true
	case channel.ManageUnmuteAll:
		return manage.UnmuteAll, "manage.unmuteAll", true
	case channel.ManageAnnounce:
		return manage.Announce, "manage.announce", true
	case channel.ManageSetAdmin:
		return manage.SetAdmin, "manage.setAdmin", true
	case channel.ManageRemoveAdmin:
		return manage.RemoveAdmin, "manage.removeAdmin", true
	case channel.ManageRename:
		return manage.Rename, "manage.rename", true
	case channel.ManageLeave:
		return manage.Leave, "manage.leave", true
	case channel.ManageListMembers:
		return manage.ListMembers, "manage.listMembers", true
	default:
		return channel.Capability{}, "manage", false
	}
}

func usable(capability channel.Capability) bool {
	return capability.Support == channel.Supported || capability.Support == channel.Conditional
}

// ValidateOutbound applies the declared capability matrix before the adapter is
// called. Every rejection names the capability so the console can explain it.
func ValidateOutbound(id channel.ChannelID, request channel.Outbound, capabilities channel.Capabilities) error {
	if id == "" || request.Target.ChannelID != id {
		return errors.New("channelhub: target belongs to another channel")
	}
	if strings.TrimSpace(request.Target.ID) == "" {
		return errors.New("channelhub: target is empty")
	}
	if request.Target.ChatType != channel.ChatPrivate && request.Target.ChatType != channel.ChatGroup {
		return errors.New("channelhub: target has no chat type")
	}

	if request.Passthrough != nil {
		return validatePassthrough(request, capabilities)
	}
	if len(request.Segments) == 0 {
		return errors.New("channelhub: message has no segments")
	}

	textSegments := 0
	for _, segment := range request.Segments {
		if err := validateSegment(segment, request.Target, capabilities); err != nil {
			return err
		}
		if segment.Type == channel.SegmentText {
			textSegments++
		}
	}

	if len(request.Mentions) > 0 {
		if textSegments == 0 {
			return errors.New("channelhub: mentions require at least one text segment")
		}
		if !usable(capabilities.Send.Mention) {
			return unsupported("mention", capabilities.Send.Mention)
		}
		if request.Target.ChatType != channel.ChatGroup {
			return errors.New("channelhub: mentions require a group conversation")
		}
		if request.ReplyTo != nil {
			return errors.New("channelhub: reply and mentions are mutually exclusive")
		}
		if err := checkChatTypes("mention", capabilities.Send.Mention, request.Target.ChatType); err != nil {
			return err
		}
		for _, mention := range request.Mentions {
			if strings.TrimSpace(mention) == "" {
				return errors.New("channelhub: mention is empty")
			}
		}
	}

	if request.ReplyTo != nil {
		if !usable(capabilities.Send.Reply) {
			return unsupported("reply", capabilities.Send.Reply)
		}
		if request.ReplyTo.ChannelID != id {
			return errors.New("channelhub: reply target belongs to another channel")
		}
		if strings.TrimSpace(request.ReplyTo.ID) == "" {
			return errors.New("channelhub: reply target is empty")
		}
		if limit := capabilities.Send.Reply.Constraints; limit != nil && limit.MaxSegments > 0 &&
			len(request.Segments) > limit.MaxSegments {
			return fmt.Errorf("%w: reply on %s allows at most %d segments",
				channel.ErrUnsupported, id, limit.MaxSegments)
		}
	} else if len(request.RestoreData) > 0 {
		return errors.New("channelhub: restore data requires a reply target")
	}
	return nil
}

func validatePassthrough(request channel.Outbound, capabilities channel.Capabilities) error {
	if len(request.Segments) > 0 || len(request.Mentions) > 0 || request.ReplyTo != nil {
		return errors.New("channelhub: passthrough cannot be combined with segments, mentions or reply")
	}
	if !usable(capabilities.Send.PassThrough) {
		return unsupported("pass-through", capabilities.Send.PassThrough)
	}
	format := strings.TrimSpace(request.Passthrough.Format)
	if format == "" {
		return errors.New("channelhub: passthrough format is empty")
	}
	if strings.ContainsAny(format, " \r\n\x00") || len(format) > 64 {
		return errors.New("channelhub: passthrough format is invalid")
	}
	if len(request.Passthrough.Data) == 0 {
		return errors.New("channelhub: passthrough data is empty")
	}
	if len(request.Passthrough.Data) > maxPassthroughBytes {
		return fmt.Errorf("%w: passthrough exceeds %d bytes", channel.ErrUnsupported, maxPassthroughBytes)
	}
	if limit := capabilities.Send.PassThrough.Constraints; limit != nil && len(limit.Formats) > 0 &&
		!containsString(limit.Formats, format) {
		return fmt.Errorf("%w: passthrough format %q is not declared", channel.ErrUnsupported, format)
	}
	return nil
}

func validateSegment(segment channel.Segment, target channel.Conversation, capabilities channel.Capabilities) error {
	switch segment.Type {
	case channel.SegmentText:
		if strings.TrimSpace(segment.Text) == "" {
			return errors.New("channelhub: text segment is empty")
		}
		if !usable(capabilities.Send.Text) {
			return unsupported("text", capabilities.Send.Text)
		}
		return checkChatTypes("text", capabilities.Send.Text, target.ChatType)
	case channel.SegmentImage, channel.SegmentFile, channel.SegmentVoice, channel.SegmentVideo:
		capability, name := mediaCapability(segment.Type, capabilities)
		if !usable(capability) {
			return unsupported(name, capability)
		}
		if segment.Media == nil {
			return fmt.Errorf("channelhub: %s segment has no media", name)
		}
		if err := checkChatTypes(name, capability, target.ChatType); err != nil {
			return err
		}
		return validateMedia(name, *segment.Media, capability.Constraints)
	default:
		return fmt.Errorf("%w: unsupported segment %q", channel.ErrUnsupported, segment.Type)
	}
}

func mediaCapability(kind channel.SegmentType, capabilities channel.Capabilities) (channel.Capability, string) {
	switch kind {
	case channel.SegmentImage:
		return capabilities.Send.Image, "image"
	case channel.SegmentFile:
		return capabilities.Send.File, "file"
	case channel.SegmentVoice:
		return capabilities.Send.Voice, "voice"
	default:
		return capabilities.Send.Video, "video"
	}
}

func validateMedia(name string, media channel.Media, constraints *channel.Constraints) error {
	source, err := normalizedSource(media)
	if err != nil {
		return fmt.Errorf("channelhub: %s: %w", name, err)
	}
	if constraints != nil {
		if len(constraints.MediaSources) > 0 && !containsSource(constraints.MediaSources, source) {
			return fmt.Errorf("%w: %s source %q is not allowed",
				channel.ErrUnsupported, name, source)
		}
		if constraints.RequiresPublicURL && source != channel.MediaSourceURL {
			return fmt.Errorf("%w: %s requires a public URL", channel.ErrUnsupported, name)
		}
		if constraints.MaxBytes > 0 && media.Size > constraints.MaxBytes {
			return fmt.Errorf("%w: %s exceeds %d bytes", channel.ErrUnsupported, name, constraints.MaxBytes)
		}
		if constraints.MaxDuration > 0 && media.Duration > constraints.MaxDuration {
			return fmt.Errorf("%w: %s exceeds %d seconds", channel.ErrUnsupported, name, constraints.MaxDuration)
		}
	}
	if media.Size < 0 || media.Duration < 0 {
		return fmt.Errorf("channelhub: %s has negative size or duration", name)
	}
	if source == channel.MediaSourceURL {
		if err := validatePublicURL(media.URL); err != nil {
			return fmt.Errorf("channelhub: %s: %w", name, err)
		}
	}
	if media.Thumbnail != nil {
		thumbSource, err := normalizedSource(*media.Thumbnail)
		if err != nil {
			return fmt.Errorf("channelhub: %s thumbnail: %w", name, err)
		}
		if thumbSource == channel.MediaSourceURL {
			if err := validatePublicURL(media.Thumbnail.URL); err != nil {
				return fmt.Errorf("channelhub: %s thumbnail: %w", name, err)
			}
		}
	}
	return nil
}

func normalizedSource(media channel.Media) (channel.MediaSource, error) {
	source := media.Source
	if source == "" {
		switch {
		case strings.TrimSpace(media.URL) != "" && strings.TrimSpace(media.BlobID) == "":
			source = channel.MediaSourceURL
		case strings.TrimSpace(media.BlobID) != "" && strings.TrimSpace(media.URL) == "":
			source = channel.MediaSourceBlob
		default:
			return "", errors.New("media needs exactly one of url or blob id")
		}
	}
	switch source {
	case channel.MediaSourceURL:
		if strings.TrimSpace(media.URL) == "" || strings.TrimSpace(media.BlobID) != "" {
			return "", errors.New("media source url needs a url and no blob id")
		}
	case channel.MediaSourceBlob:
		if strings.TrimSpace(media.BlobID) == "" || strings.TrimSpace(media.URL) != "" {
			return "", errors.New("media source blob needs a blob id and no url")
		}
	default:
		return "", fmt.Errorf("unknown media source %q", source)
	}
	return source, nil
}

func checkChatTypes(name string, capability channel.Capability, chatType channel.ChatType) error {
	if capability.Constraints == nil || len(capability.Constraints.ChatTypes) == 0 {
		return nil
	}
	for _, allowed := range capability.Constraints.ChatTypes {
		if allowed == chatType {
			return nil
		}
	}
	return fmt.Errorf("%w: %s is not available in %s chats", channel.ErrUnsupported, name, chatType)
}

func unsupported(name string, capability channel.Capability) error {
	if strings.TrimSpace(capability.Reason) != "" {
		return fmt.Errorf("%w: %s (%s)", channel.ErrUnsupported, name, capability.Reason)
	}
	return fmt.Errorf("%w: %s", channel.ErrUnsupported, name)
}

func containsSource(values []channel.MediaSource, target channel.MediaSource) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(value, target) {
			return true
		}
	}
	return false
}

func validatePublicURL(value string) error {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%w: media URL must be public HTTP(S)", channel.ErrUnsupported)
	}
	if parsed.User != nil {
		return fmt.Errorf("%w: media URL must not contain credentials", channel.ErrUnsupported)
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || host == "localhost.localdomain" {
		return fmt.Errorf("%w: media URL must point to a public host", channel.ErrUnsupported)
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()) {
		return fmt.Errorf("%w: media URL must point to a public address", channel.ErrUnsupported)
	}
	return nil
}
