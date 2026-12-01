package wechat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"relaybot/adapters/wechat/core"
	"relaybot/adapters/wechat/media"
	"relaybot/channel"
)

const DefaultChannel channel.ChannelID = "wechat:default"

// statusRefreshInterval bounds how long the host can believe a logged-in
// account is still online when Core stops sending its status through the
// message stream. It is a poll, not a subscription: Core has no status event
// stream today.
const statusRefreshInterval = 30 * time.Second

type LoginStatus interface {
	LoginStatus(context.Context) (core.LoginStatus, error)
}

// Adapter is the only component in the ChannelHub send path that understands
// Golem's receipt and quote identifiers. The engine never receives the Core
// client through this interface.
//
// Go: 适配器在实现 side，天然可以持有平台专用的 *core.Client 和
// core.LoginStatus；上层只看到 channel.ChannelID / Outbound / Receipt。
// 这就是“接受具体、返回抽象”的边界写法——平台类型不会漏到 engine。
type Adapter struct {
	core  *core.Client
	login LoginStatus
	blobs channel.BlobStore

	statusMu   sync.Mutex
	lastStatus string
}

// SetBlobStore attaches the host media directory. Without it the adapter can
// still report text and public image URLs, but cannot stage inbound bytes or
// send blob-backed images.
func (a *Adapter) SetBlobStore(blobs channel.BlobStore) {
	if a != nil {
		a.blobs = blobs
	}
}

func New(client *core.Client, login LoginStatus) *Adapter {
	return &Adapter{core: client, login: login}
}

func (a *Adapter) ID() channel.ChannelID { return DefaultChannel }

func (a *Adapter) Capabilities() channel.Capabilities {
	supported := channel.Capability{Support: channel.Supported}
	groupOnly := channel.Capability{
		Support:     channel.Conditional,
		Reason:      "WeChat only allows mentions in group chats",
		Constraints: &channel.Constraints{ChatTypes: []channel.ChatType{channel.ChatGroup}},
	}
	urlOnly := channel.Capability{
		Support:     channel.Conditional,
		Reason:      "WeChat Core sends this media type from HTTP(S) addresses",
		Constraints: &channel.Constraints{MediaSources: []channel.MediaSource{channel.MediaSourceURL}},
	}
	imageSend := channel.Capability{
		Support: channel.Supported,
		Constraints: &channel.Constraints{
			MediaSources: []channel.MediaSource{channel.MediaSourceURL, channel.MediaSourceBlob},
			MaxBytes:     media.MaxImageBytes,
		},
	}
	imageReceive := channel.Capability{
		Support:     channel.Conditional,
		Reason:      "inbound images are staged when Core can download them",
		Constraints: &channel.Constraints{MaxBytes: media.MaxImageBytes},
	}
	voiceReceive := channel.Capability{
		Support:     channel.Conditional,
		Reason:      "inbound voices are staged from Core's voice download endpoint",
		Constraints: &channel.Constraints{MaxBytes: 20 << 20},
	}
	groupRole := func(role, reason string) channel.Capability {
		return channel.Capability{
			Support: channel.Conditional,
			Reason:  reason,
			Constraints: &channel.Constraints{
				ChatTypes:            []channel.ChatType{channel.ChatGroup},
				RequiresPlatformRole: role,
			},
		}
	}
	noMute := channel.Capability{Support: channel.Unsupported, Reason: "WeChat groups have no mute API"}
	return channel.Capabilities{
		Send: channel.SendCapabilities{
			Text:        supported,
			Mention:     groupOnly,
			Reply:       supported,
			Image:       imageSend,
			File:        urlOnly,
			Voice:       urlOnly,
			Video:       urlOnly,
			PassThrough: channel.Capability{Support: channel.Unsupported, Reason: "WeChat Core has no raw payload API"},
		},
		Receive: channel.ReceiveCapabilities{
			Text:    supported,
			Quote:   supported,
			Mention: supported,
			Image:   imageReceive,
			File:    channel.Capability{Support: channel.Unsupported, Reason: "WeChat Core exposes no stable file download API"},
			Voice:   voiceReceive,
			Video:   channel.Capability{Support: channel.Unsupported, Reason: "WeChat Core exposes no stable video download API"},
		},
		Session: channel.SessionCapabilities{RecallOwn: supported},
		Manage: channel.ManageCapabilities{
			Invite:      groupRole("owner_or_admin", "WeChat requires the bot to be owner or admin"),
			Remove:      groupRole("owner_or_admin", "WeChat requires the bot to be owner or admin"),
			Mute:        noMute,
			Unmute:      noMute,
			MuteAll:     noMute,
			UnmuteAll:   noMute,
			Announce:    groupRole("owner_or_admin", "WeChat requires the bot to be owner or admin"),
			SetAdmin:    groupRole("owner", "WeChat requires the bot to be group owner"),
			RemoveAdmin: groupRole("owner", "WeChat requires the bot to be group owner"),
			Rename:      groupRole("owner_or_admin", "WeChat requires the bot to be owner or admin"),
			Leave:       supported,
			ListMembers: supported,
		},
	}
}

// Manage implements channel.Manager for the operations WeChat actually exposes.
// Mute operations are advertised as unsupported and rejected locally.
func (a *Adapter) Manage(ctx context.Context, request channel.ManageRequest) (channel.ManageResult, error) {
	if a == nil || a.core == nil {
		return channel.ManageResult{}, fmt.Errorf("%w: WeChat Core is not initialized", channel.ErrUnavailable)
	}
	if request.Target.ChannelID != a.ID() {
		return channel.ManageResult{}, fmt.Errorf("%w: manage target belongs to another channel", channel.ErrPermission)
	}
	target := request.Target.ID
	members := request.Members
	var err error
	switch request.Action {
	case channel.ManageInvite:
		// Small groups accept a direct add; larger groups need an invitation the
		// member confirms. Core exposes no size check here, so a failed add is
		// retried once as an invitation.
		if err = a.core.AddChatroomMembers(ctx, target, members); err != nil {
			if inviteErr := a.core.InviteChatroomMembers(ctx, target, members); inviteErr != nil {
				return channel.ManageResult{}, manageError(fmt.Errorf("add members: %v; invite: %w", err, inviteErr))
			}
		}
		return channel.ManageResult{Affected: append([]string(nil), members...)}, nil
	case channel.ManageRemove:
		err = a.core.RemoveChatroomMembers(ctx, target, members)
	case channel.ManageAnnounce:
		err = a.core.SetChatroomAnnouncement(ctx, target, request.Text)
	case channel.ManageSetAdmin:
		err = a.core.AddChatroomAdmins(ctx, target, members)
	case channel.ManageRemoveAdmin:
		err = a.core.RemoveChatroomAdmins(ctx, target, members)
	case channel.ManageRename:
		err = a.core.RenameChatroom(ctx, target, request.Text)
	case channel.ManageLeave:
		err = a.core.QuitChatroom(ctx, target)
	case channel.ManageListMembers:
		var list []core.ChatroomMember
		if list, err = a.core.ChatroomMembers(ctx, target); err != nil {
			return channel.ManageResult{}, manageError(err)
		}
		result := channel.ManageResult{Members: make([]channel.GroupMember, 0, len(list))}
		for _, member := range list {
			result.Members = append(result.Members, channel.GroupMember{
				ID: member.Username, Name: member.Nickname, DisplayName: member.DisplayName,
			})
		}
		return result, nil
	case channel.ManageMute, channel.ManageUnmute, channel.ManageMuteAll, channel.ManageUnmuteAll:
		return channel.ManageResult{}, fmt.Errorf("%w: WeChat groups have no mute API", channel.ErrUnsupported)
	default:
		return channel.ManageResult{}, fmt.Errorf("%w: unknown manage action %q", channel.ErrUnsupported, request.Action)
	}
	if err != nil {
		return channel.ManageResult{}, manageError(err)
	}
	result := channel.ManageResult{}
	switch request.Action {
	case channel.ManageRemove, channel.ManageSetAdmin, channel.ManageRemoveAdmin:
		result.Affected = append([]string(nil), members...)
	}
	return result, nil
}

// manageError maps Core's login failure to the host sentinel. Permission
// failures stay platform errors: only Core knows the bot's role in a group.
func manageError(err error) error {
	if core.IsNotLoggedIn(err) {
		return fmt.Errorf("%w: %w", channel.ErrUnavailable, err)
	}
	return err
}

func (a *Adapter) Send(ctx context.Context, request channel.Outbound) (channel.Receipt, error) {
	if a == nil || a.core == nil {
		return channel.Receipt{}, fmt.Errorf("%w: WeChat Core is not initialized", channel.ErrUnavailable)
	}
	if request.Passthrough != nil {
		return channel.Receipt{}, fmt.Errorf("%w: WeChat has no passthrough", channel.ErrUnsupported)
	}
	if request.ReplyTo == nil && len(request.RestoreData) > 0 {
		return channel.Receipt{}, fmt.Errorf("%w: restore data requires a reply target", channel.ErrUnavailable)
	}
	if len(request.Segments) == 0 {
		return channel.Receipt{}, fmt.Errorf("%w: message has no segments", channel.ErrUnsupported)
	}

	// A mixed message becomes several WeChat messages. Mentions and the quote
	// ride on the first text segment; later segments are independent.
	receipt := channel.Receipt{SentAt: time.Now()}
	quoted := false
	mentioned := false
	for _, segment := range request.Segments {
		part := channel.Outbound{Target: request.Target}
		if segment.Type == channel.SegmentText {
			if !quoted {
				part.ReplyTo = request.ReplyTo
				part.RestoreData = request.RestoreData
				quoted = true
			}
			if !mentioned {
				part.Mentions = request.Mentions
				mentioned = true
			}
		}
		var coreReceipt core.Receipt
		var err error
		if segment.Type == channel.SegmentText {
			coreReceipt, err = a.sendText(ctx, part, segment.Text, part.Mentions)
		} else {
			coreReceipt, err = a.sendMedia(ctx, request.Target.ID, segment)
		}
		if err != nil {
			receipt.Outcome = channel.OutcomeFailed
			var unknown *core.SendOutcomeUnknownError
			if errors.As(err, &unknown) {
				receipt.Outcome = channel.OutcomeUnknown
				return receipt, fmt.Errorf("%w: %w", channel.ErrOutcomeUnknown, err)
			}
			if core.IsNotLoggedIn(err) {
				return receipt, fmt.Errorf("%w: %w", channel.ErrUnavailable, err)
			}
			return receipt, err
		}
		reference := channel.MessageRef{
			ChannelID:   a.ID(),
			ID:          receiptID(coreReceipt),
			RestoreData: receiptData(coreReceipt),
		}
		receipt.Messages = append(receipt.Messages, reference)
		if len(receipt.Messages) == 1 {
			receipt.RestoreData = receiptData(coreReceipt)
		}
		if !coreReceipt.CreatedAt.IsZero() {
			receipt.SentAt = coreReceipt.CreatedAt
		}
	}
	receipt.Outcome = channel.OutcomeSucceeded
	return receipt, nil
}

func (a *Adapter) sendText(ctx context.Context, request channel.Outbound, text string, mentions []string) (core.Receipt, error) {
	if request.ReplyTo == nil {
		return a.core.SendText(ctx, request.Target.ID, text, mentions)
	}
	refer, err := decodeQuote(request)
	if err != nil {
		return core.Receipt{}, err
	}
	return a.core.SendQuote(ctx, request.Target.ID, text, refer)
}

// Recall revokes a message previously sent by this bot account. It trusts only
// adapter-owned RestoreData, never a caller-supplied client_id/new_id pair.
func (a *Adapter) Recall(ctx context.Context, request channel.RecallRequest) error {
	if a == nil || a.core == nil {
		return fmt.Errorf("%w: WeChat Core is not initialized", channel.ErrUnavailable)
	}
	if request.Target.ChannelID != a.ID() || request.Message.ChannelID != a.ID() {
		return fmt.Errorf("%w: recall target belongs to another channel", channel.ErrPermission)
	}
	var reference receiptReference
	if len(request.Message.RestoreData) == 0 || json.Unmarshal(request.Message.RestoreData, &reference) != nil {
		return fmt.Errorf("%w: message has no adapter receipt", channel.ErrUnsupported)
	}
	if reference.NewID == 0 || reference.ClientID == "" {
		return fmt.Errorf("%w: stored receipt cannot be recalled", channel.ErrUnsupported)
	}
	clientID, err := strconv.ParseInt(reference.ClientID, 10, 64)
	if err != nil || clientID == 0 {
		return fmt.Errorf("%w: invalid client id in receipt", channel.ErrUnsupported)
	}
	created := reference.CreatedAt
	if created.IsZero() {
		created = reference.ServerTime
	}
	if created.IsZero() {
		return fmt.Errorf("%w: stored receipt has no create time", channel.ErrUnsupported)
	}
	_, err = a.core.RevokeMessage(ctx, request.Target.ID, clientID, reference.NewID, created.Unix())
	if err != nil {
		if core.IsNotLoggedIn(err) {
			return fmt.Errorf("%w: %w", channel.ErrUnavailable, err)
		}
		return err
	}
	return nil
}

func (a *Adapter) sendMedia(ctx context.Context, target string, segment channel.Segment) (core.Receipt, error) {
	if segment.Media == nil {
		return core.Receipt{}, fmt.Errorf("%w: media segment has no source", channel.ErrUnsupported)
	}
	source := segment.Media.Source
	if source == "" {
		switch {
		case segment.Media.URL != "" && segment.Media.BlobID == "":
			source = channel.MediaSourceURL
		case segment.Media.BlobID != "" && segment.Media.URL == "":
			source = channel.MediaSourceBlob
		}
	}
	switch segment.Type {
	case channel.SegmentImage:
		if source == channel.MediaSourceURL {
			return a.core.SendImageURL(ctx, target, segment.Media.URL)
		}
		if source == channel.MediaSourceBlob && a.blobs != nil {
			reader, err := a.blobs.Open(ctx, segment.Media.BlobID)
			if err != nil {
				return core.Receipt{}, fmt.Errorf("%w: %w", channel.ErrNotFound, err)
			}
			defer reader.Close()
			data, err := io.ReadAll(io.LimitReader(reader, media.MaxImageBytes+1))
			if err != nil {
				return core.Receipt{}, err
			}
			if len(data) > media.MaxImageBytes {
				return core.Receipt{}, fmt.Errorf("%w: image exceeds %d bytes", channel.ErrUnsupported, media.MaxImageBytes)
			}
			name := segment.Media.Name
			if strings.TrimSpace(name) == "" {
				name = "image.png"
			}
			return a.core.SendImage(ctx, target, data, name)
		}
		return core.Receipt{}, fmt.Errorf("%w: WeChat image needs a url or blob", channel.ErrUnsupported)
	}
	if source != channel.MediaSourceURL {
		return core.Receipt{}, fmt.Errorf("%w: WeChat accepts urls for this media type", channel.ErrUnsupported)
	}
	address := segment.Media.URL
	switch segment.Type {
	case channel.SegmentFile:
		return a.core.SendFile(ctx, target, segment.Media.Name, address)
	case channel.SegmentVoice:
		return a.core.SendVoice(ctx, target, address, segment.Media.Duration, segment.Media.Format)
	case channel.SegmentVideo:
		return a.core.SendVideo(ctx, target, address, segment.Media.ThumbnailURL(), segment.Media.Duration)
	default:
		return core.Receipt{}, fmt.Errorf("%w: unsupported media segment %q", channel.ErrUnsupported, segment.Type)
	}
}

func (a *Adapter) Account(ctx context.Context) (channel.Account, error) {
	if a == nil || a.login == nil {
		return channel.Account{}, fmt.Errorf("%w: login status is unavailable", channel.ErrUnavailable)
	}
	status, err := a.login.LoginStatus(ctx)
	if err != nil {
		return channel.Account{}, err
	}
	return channel.Account{ID: status.Account.Username, Name: status.Account.Nickname, Online: status.Account.Online}, nil
}

// Run translates Golem's message stream into platform-independent events.
// Sink failures cancel the stream: continuing would silently drop events.
func (a *Adapter) Run(ctx context.Context, sink channel.EventSink) error {
	if sink == nil {
		return errors.New("wechat: event sink is nil")
	}
	// Report the login state before touching Core's stream, so the host can
	// reject sends with a useful reason while WeChat is logged out.
	account := a.reportAccountStatus(ctx, sink)
	if a == nil || a.core == nil {
		return fmt.Errorf("%w: WeChat Core is not initialized", channel.ErrUnavailable)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go a.watchAccountStatus(runCtx, sink)
	var mu sync.Mutex
	var sinkErr error
	err := a.core.StreamMessages(runCtx, func(incoming core.Incoming) {
		event, ok := a.translate(runCtx, incoming, account)
		if !ok {
			return
		}
		if submitErr := sink.Submit(runCtx, event); submitErr != nil {
			mu.Lock()
			if sinkErr == nil {
				sinkErr = submitErr
				cancel()
			}
			mu.Unlock()
		}
	})
	mu.Lock()
	defer mu.Unlock()
	if sinkErr != nil {
		return sinkErr
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// The stream ended while the host is still running. Re-check login instead
	// of assuming failure: a Core restart may reconnect without a logout.
	a.reportAccountStatus(ctx, sink)
	return err
}

// reportAccountStatus submits one account.status event and returns the account
// snapshot used for message translation. It is best effort: a status failure
// must not stop message delivery, and the next poll retries.
func (a *Adapter) reportAccountStatus(ctx context.Context, sink channel.EventSink) core.Account {
	if a == nil || sink == nil {
		return core.Account{}
	}
	account := core.Account{}
	state := channel.AccountOffline
	reason := "login status is unavailable"
	if a.login != nil {
		status, err := a.login.LoginStatus(ctx)
		switch {
		case err != nil:
			reason = err.Error()
		case status.Account.Online:
			account = status.Account
			state = channel.AccountOnline
			reason = ""
		default:
			account = status.Account
			reason = "account is not logged in"
		}
	}
	reason = statusReason(reason)
	// The 30-second poll must not flood the event sink with identical states.
	signature := string(state) + "\x00" + reason + "\x00" + account.Username + "\x00" + account.Nickname
	a.statusMu.Lock()
	unchanged := a.lastStatus == signature
	a.statusMu.Unlock()
	if unchanged {
		return account
	}
	submitErr := sink.Submit(ctx, channel.Event{
		ChannelID:  DefaultChannel,
		Type:       channel.EventAccountStatus,
		OccurredAt: time.Now(),
		Account: &channel.AccountStatus{
			Account: channel.Account{
				ID: account.Username, Name: account.Nickname,
				Online: state == channel.AccountOnline,
			},
			State:  state,
			Reason: reason,
		},
	})
	if submitErr == nil {
		a.statusMu.Lock()
		a.lastStatus = signature
		a.statusMu.Unlock()
	}
	return account
}

func (a *Adapter) watchAccountStatus(ctx context.Context, sink channel.EventSink) {
	ticker := time.NewTicker(statusRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.reportAccountStatus(ctx, sink)
		}
	}
}

func statusReason(reason string) string {
	reason = strings.TrimSpace(reason)
	if len(reason) > 200 {
		return reason[:200]
	}
	return reason
}

// Translate is exported for contract tests and future adapters that reuse the
// same WeChat message shape. It skips read receipts that are not messages.
func Translate(incoming core.Incoming, account core.Account) (channel.Event, bool) {
	return translateMessage(context.Background(), nil, nil, incoming, account)
}

// translate runs the full inbound pipeline, including staging image and voice
// bytes into the host media store.
func (a *Adapter) translate(ctx context.Context, incoming core.Incoming, account core.Account) (channel.Event, bool) {
	if a == nil {
		return translateMessage(ctx, nil, nil, incoming, account)
	}
	return translateMessage(ctx, a.core, a.blobs, incoming, account)
}

func translateMessage(ctx context.Context, client *core.Client, blobs channel.BlobStore, incoming core.Incoming, account core.Account) (channel.Event, bool) {
	if strings.TrimSpace(incoming.MessageType) == "51" {
		return channel.Event{}, false
	}
	conversationID := incoming.SenderID
	chatType := channel.ChatPrivate
	if incoming.RoomID != "" {
		conversationID = incoming.RoomID
		chatType = channel.ChatGroup
	}
	messageID := firstNonEmpty(incoming.CoreNewID, incoming.CoreID, incoming.CoreKey)
	if messageID == "" {
		sum := sha256.Sum256([]byte(incoming.SenderID + "\x00" + incoming.Body + "\x00" + incoming.RawJSON + "\x00" + incoming.Timestamp.String()))
		messageID = hex.EncodeToString(sum[:12])
	}
	restore, _ := json.Marshal(wireMessageRef{
		Key: incoming.CoreKey, ID: incoming.CoreID, NewID: incoming.CoreNewID,
	})
	ref := channel.MessageRef{ChannelID: DefaultChannel, ID: messageID, RestoreData: restore}
	kind := channel.MessageKindChat
	switch strings.TrimSpace(incoming.MessageType) {
	case "10000", "10002", "37", "50":
		kind = channel.MessageKindSystem
	}

	// The adapter owns parsing of the platform payload. The engine receives a
	// scrubbed body and neutral segments; raw XML stays in Passthrough.
	description := media.Describe(incoming.MessageType, incoming.Body, incoming.RawJSON)
	body := strings.TrimSpace(description.Body)
	if body == "" && description.Kind == media.KindText {
		body = strings.TrimSpace(incoming.Body)
	}
	segments := make([]channel.Segment, 0, 2)
	if body != "" {
		segments = append(segments, channel.Segment{Type: channel.SegmentText, Text: body})
	}
	switch description.Kind {
	case media.KindImage:
		if segment := inboundImageSegment(ctx, client, blobs, incoming, description.Image); segment != nil {
			segments = append(segments, *segment)
		}
	case media.KindVoice:
		if segment := inboundVoiceSegment(ctx, client, blobs, incoming, description.Voice); segment != nil {
			segments = append(segments, *segment)
		}
	}
	if len(segments) == 0 && body != "" {
		segments = append(segments, channel.Segment{Type: channel.SegmentText, Text: body})
	}

	message := &channel.Message{
		Ref:          ref,
		Kind:         kind,
		MentionedBot: incoming.MentionedFor(account),
		QuotedBot:    incoming.QuotedBotFor(account),
		Segments:     segments,
	}
	if strings.TrimSpace(incoming.RawJSON) != "" {
		message.Passthrough = &channel.Passthrough{
			Format: "wechat.raw", Data: json.RawMessage(incoming.RawJSON),
		}
	}
	if strings.TrimSpace(incoming.QuoteSenderID) != "" || strings.TrimSpace(incoming.QuoteText) != "" {
		message.Quote = &channel.Quote{
			Ref:    channel.MessageRef{ChannelID: DefaultChannel},
			Sender: channel.Actor{ChannelID: DefaultChannel, ID: incoming.QuoteSenderID},
			Text:   incoming.QuoteText,
		}
	}
	event := channel.Event{
		ID:           messageID,
		ChannelID:    DefaultChannel,
		Type:         channel.EventMessageCreated,
		OccurredAt:   incoming.Timestamp,
		Conversation: channel.Conversation{ChannelID: DefaultChannel, ID: conversationID, ChatType: chatType, Name: incoming.RoomName},
		Sender:       channel.Actor{ChannelID: DefaultChannel, ID: incoming.SenderID, Name: incoming.SenderName},
		Message:      message,
		Raw:          json.RawMessage(incoming.RawJSON),
	}
	for _, mention := range incoming.Remind {
		if strings.TrimSpace(mention) == "" {
			continue
		}
		event.Message.Mentions = append(event.Message.Mentions, channel.Actor{
			ChannelID: DefaultChannel, ID: mention,
		})
	}
	return event, true
}

// inboundImageSegment downloads one inbound image and stages it as a host blob.
// When downloading is impossible it falls back to a public URL; when neither is
// available the text placeholder is all the platform can expose.
func inboundImageSegment(ctx context.Context, client *core.Client, blobs channel.BlobStore, incoming core.Incoming, image *media.Image) *channel.Segment {
	if image == nil {
		return nil
	}
	if image.ID == 0 {
		image.ID, _ = strconv.ParseUint(strings.TrimSpace(incoming.CoreID), 10, 64)
	}
	if image.NewID == 0 {
		image.NewID, _ = strconv.ParseUint(strings.TrimSpace(incoming.CoreNewID), 10, 64)
	}
	if strings.TrimSpace(image.Sender) == "" {
		image.Sender = incoming.SenderID
	}
	result := &channel.Media{
		Name:   "image",
		MIME:   imageMIME(image),
		Size:   int64(image.Size),
		Width:  image.Width,
		Height: image.Height,
	}
	if blobs != nil {
		data, contentType, err := downloadImage(ctx, client, image)
		if err == nil && len(data) > 0 {
			if contentType == "" {
				contentType = result.MIME
			}
			if blob, putErr := blobs.Put(ctx, data, channel.BlobMeta{Name: result.Name, MIME: contentType}); putErr == nil {
				result.Source = channel.MediaSourceBlob
				result.BlobID = blob.ID
				result.MIME = blob.MIME
				result.Size = blob.Size
				return &channel.Segment{Type: channel.SegmentImage, Media: result}
			}
		}
	}
	if _, err := media.ValidateURL(image.URL); err == nil {
		result.Source = channel.MediaSourceURL
		result.URL = image.URL
		return &channel.Segment{Type: channel.SegmentImage, Media: result}
	}
	return nil
}

func inboundVoiceSegment(ctx context.Context, client *core.Client, blobs channel.BlobStore, incoming core.Incoming, voice *media.VoiceMeta) *channel.Segment {
	if voice == nil || voice.Length == 0 || blobs == nil || client == nil {
		return nil
	}
	id, newID := voice.ID, voice.NewID
	if id == 0 {
		id, _ = strconv.ParseUint(strings.TrimSpace(incoming.CoreID), 10, 64)
	}
	if newID == 0 {
		newID, _ = strconv.ParseUint(strings.TrimSpace(incoming.CoreNewID), 10, 64)
	}
	data, contentType, err := client.DownloadVoice(ctx, id, newID, voice.Length, "voice.silk")
	if err != nil || len(data) == 0 {
		return nil
	}
	blob, err := blobs.Put(ctx, data, channel.BlobMeta{Name: "voice.silk", MIME: contentType})
	if err != nil {
		return nil
	}
	return &channel.Segment{Type: channel.SegmentVoice, Media: &channel.Media{
		Source:   channel.MediaSourceBlob,
		BlobID:   blob.ID,
		Name:     "voice.silk",
		MIME:     blob.MIME,
		Size:     blob.Size,
		Duration: int(voice.DurationMS / 1000),
		Format:   strconv.Itoa(voice.Format),
	}}
}

func imageMIME(image *media.Image) string {
	if image == nil {
		return ""
	}
	if extension := strings.TrimPrefix(strings.ToLower(imageFormatSuffix(image)), "."); extension != "" {
		if guessed := mime.TypeByExtension("." + extension); guessed != "" {
			return guessed
		}
	}
	return "image/jpeg"
}

func imageFormatSuffix(image *media.Image) string {
	for _, raw := range []string{image.URL, image.ThumbURL} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if index := strings.Index(raw, "?"); index >= 0 {
			raw = raw[:index]
		}
		if index := strings.LastIndex(raw, "."); index >= 0 {
			return raw[index:]
		}
	}
	return ""
}

// downloadImage tries every source Core can expose, in order: a public URL, a
// 4.x CDN file id/key pair, then the message download endpoint.
func downloadImage(ctx context.Context, client *core.Client, image *media.Image) ([]byte, string, error) {
	var lastErr error
	for _, address := range []string{image.URL, image.ThumbURL} {
		if strings.TrimSpace(address) == "" {
			continue
		}
		data, contentType, err := media.Fetch(ctx, address)
		if err == nil && len(data) > 0 {
			return data, contentType, nil
		}
		lastErr = err
	}
	if client == nil {
		if lastErr != nil {
			return nil, "", lastErr
		}
		return nil, "", errors.New("image has no downloadable source")
	}
	for _, pair := range [][2]string{{image.FileID, image.Key}, {image.ThumbFileID, image.ThumbKey}} {
		if strings.TrimSpace(pair[0]) == "" || strings.TrimSpace(pair[1]) == "" {
			continue
		}
		data, contentType, err := client.DownloadCDNImage(ctx, pair[0], pair[1])
		if err == nil && len(data) > 0 {
			return data, contentType, nil
		}
		lastErr = err
	}
	if image.ID != 0 || image.NewID != 0 {
		data, err := client.DownloadImage(ctx, image.ID, image.NewID, image.Sender, image.Size)
		if err == nil && len(data) > 0 {
			return data, http.DetectContentType(data), nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("image has no downloadable source")
	}
	return nil, "", lastErr
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// ReplyReference turns a Golem quote block into the adapter-bound half of an
// outbound request. The engine may carry it, but only this package interprets
// RestoreData.
func (a *Adapter) ReplyReference(message channel.Message) *channel.Outbound {
	refer := core.QuoteRefer{Type: 1}
	if message.Quote != nil {
		refer.FromUser = message.Quote.Sender.ID
		refer.Content = message.Quote.Text
	}
	if len(message.Ref.RestoreData) > 0 {
		var wire wireMessageRef
		if json.Unmarshal(message.Ref.RestoreData, &wire) == nil {
			refer.NewID, _ = strconv.ParseUint(firstNonEmpty(wire.NewID, wire.ID, wire.Key), 10, 64)
		}
	}
	if refer.NewID == 0 {
		refer.NewID, _ = strconv.ParseUint(message.Ref.ID, 10, 64)
	}
	if refer.NewID == 0 {
		return nil
	}
	restore, _ := json.Marshal(refer)
	return &channel.Outbound{
		ReplyTo:     &channel.MessageRef{ChannelID: a.ID(), ID: strconv.FormatUint(refer.NewID, 10)},
		RestoreData: restore,
	}
}

// LegacyReceipt exposes the native receipt to untouched legacy record writers.
// It parses only adapter-owned RestoreData; the generic ChannelHub model does
// not expose Core identifiers.
func (a *Adapter) LegacyReceipt(receipt channel.Receipt) (core.Receipt, bool) {
	var reference receiptReference
	if len(receipt.RestoreData) == 0 || json.Unmarshal(receipt.RestoreData, &reference) != nil {
		return core.Receipt{}, false
	}
	return core.Receipt{
		ID:         reference.ID,
		NewID:      reference.NewID,
		ClientID:   reference.ClientID,
		CreatedAt:  receipt.SentAt,
		ServerTime: reference.ServerTime,
	}, true
}

func decodeQuote(request channel.Outbound) (core.QuoteRefer, error) {
	var refer core.QuoteRefer
	if len(request.RestoreData) == 0 {
		return refer, fmt.Errorf("%w: quote has no adapter reference", channel.ErrUnavailable)
	}
	if err := json.Unmarshal(request.RestoreData, &refer); err != nil {
		return refer, fmt.Errorf("%w: invalid quote reference", channel.ErrUnavailable)
	}
	if refer.NewID == 0 {
		return refer, fmt.Errorf("%w: quote reference has no new_id", channel.ErrUnavailable)
	}
	if request.ReplyTo != nil && request.ReplyTo.ID != "" &&
		request.ReplyTo.ID != strconv.FormatUint(refer.NewID, 10) {
		return refer, fmt.Errorf("%w: quote reference does not match message id", channel.ErrUnavailable)
	}
	return refer, nil
}

func receiptData(receipt core.Receipt) json.RawMessage {
	data, _ := json.Marshal(receiptReference{
		ID:         receipt.ID,
		NewID:      receipt.NewID,
		ClientID:   receipt.ClientID,
		CreatedAt:  receipt.CreatedAt,
		ServerTime: receipt.ServerTime,
	})
	return data
}

func receiptID(receipt core.Receipt) string {
	if receipt.NewID != 0 {
		return strconv.FormatUint(receipt.NewID, 10)
	}
	if receipt.ID != 0 {
		return strconv.FormatUint(receipt.ID, 10)
	}
	if receipt.ClientID != "" {
		return "client:" + receipt.ClientID
	}
	return ""
}

type wireMessageRef struct {
	Key   string `json:"key,omitempty"`
	ID    string `json:"id,omitempty"`
	NewID string `json:"new_id,omitempty"`
}

type receiptReference struct {
	ID         uint64    `json:"id"`
	NewID      uint64    `json:"new_id"`
	ClientID   string    `json:"client_id"`
	CreatedAt  time.Time `json:"created_at,omitempty"`
	ServerTime time.Time `json:"server_time,omitempty"`
}
