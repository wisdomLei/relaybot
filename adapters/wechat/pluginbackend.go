package wechat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"relaybot/adapters/wechat/core"
	"relaybot/adapters/wechat/coremgr"
	"relaybot/adapters/wechat/media"
	"relaybot/internal/channelops"
)

// PluginBackend implements channelops.Backend for WeChat. It owns every
// platform-specific detail the legacy plugin ABI needs: Core receipts, quote
// payloads, image parsing, CDN decryption and chat-type detection.
type PluginBackend struct {
	manager *coremgr.Manager
}

var _ channelops.Backend = (*PluginBackend)(nil)

func NewPluginBackend(manager *coremgr.Manager) *PluginBackend {
	return &PluginBackend{manager: manager}
}

func (b *PluginBackend) client() *core.Client {
	if b == nil || b.manager == nil {
		return nil
	}
	return b.manager.Client()
}

func (b *PluginBackend) LoginStatus(ctx context.Context) (channelops.Account, error) {
	if b == nil || b.manager == nil {
		return channelops.Account{}, unavailable("核心客户端不可用")
	}
	status, err := b.manager.LoginStatus(ctx)
	if err != nil {
		if core.IsNotLoggedIn(err) {
			// A logged-out account is a normal state for account.current; the
			// SDK reports Online=false rather than an error.
			return channelops.Account{}, nil
		}
		return channelops.Account{}, mapCoreError(err)
	}
	return channelops.Account{
		ID:     status.Account.Username,
		Name:   status.Account.Nickname,
		Online: status.Account.Online,
	}, nil
}

func (b *PluginBackend) SendText(ctx context.Context, target, text string, mentions []string) (channelops.Receipt, error) {
	client := b.client()
	if client == nil {
		return channelops.Receipt{}, unavailable("核心客户端不可用")
	}
	receipt, err := client.SendText(ctx, target, text, mentions)
	if err != nil {
		return channelops.Receipt{}, mapCoreError(err)
	}
	return receiptOf(receipt), nil
}

func (b *PluginBackend) SendQuote(ctx context.Context, target, text string, quote channelops.Quote) (channelops.Receipt, error) {
	client := b.client()
	if client == nil {
		return channelops.Receipt{}, unavailable("核心客户端不可用")
	}
	refer := core.QuoteRefer{Type: 1, NewID: quote.NewID, FromUser: quote.Sender, Content: quote.Content}
	receipt, err := client.SendQuote(ctx, target, text, refer)
	if err != nil {
		return channelops.Receipt{}, mapCoreError(err)
	}
	return receiptOf(receipt), nil
}

func (b *PluginBackend) SendImage(ctx context.Context, target string, data []byte, name string) (channelops.Receipt, error) {
	client := b.client()
	if client == nil {
		return channelops.Receipt{}, unavailable("核心客户端不可用")
	}
	receipt, err := client.SendImage(ctx, target, data, name)
	if err != nil {
		return channelops.Receipt{}, mapCoreError(err)
	}
	return receiptOf(receipt), nil
}

// DownloadImage resolves an image from, in order: a direct CDN URL carried by
// the message, Core's decryption endpoint for WeChat 4.x file ids, and Core's
// message download endpoint.
func (b *PluginBackend) DownloadImage(ctx context.Context, request channelops.ImageRequest) ([]byte, error) {
	image := &media.Image{URL: request.URL, Size: request.Size, MD5: request.MD5, Key: request.Key}
	if len(request.Raw) > 0 {
		if parsed, err := media.ParseCurrentImage(request.Raw); err == nil {
			mergeImage(image, parsed)
		}
		if quote, err := media.ParseQuote(request.Raw); err == nil && quote.Image != nil {
			mergeImage(image, quote.Image)
		}
	}
	var mediaErr error
	if rawURL := firstNonEmptyString(image.URL, image.ThumbURL); rawURL != "" {
		data, _, err := media.Fetch(ctx, rawURL)
		if err == nil {
			return data, nil
		}
		mediaErr = err
	}
	client := b.client()
	// WeChat 4.x images carry an opaque CDN file id plus an AES key instead of
	// an HTTP URL. Core decrypts and returns the bytes for that pair.
	if image.FileID != "" && image.Key != "" && client != nil {
		data, _, err := client.DownloadCDNImage(ctx, image.FileID, image.Key)
		if err == nil {
			return data, nil
		}
		mediaErr = err
	}
	if image.ThumbFileID != "" && image.ThumbKey != "" &&
		(image.ThumbFileID != image.FileID || image.ThumbKey != image.Key) && client != nil {
		data, _, err := client.DownloadCDNImage(ctx, image.ThumbFileID, image.ThumbKey)
		if err == nil {
			return data, nil
		}
		mediaErr = err
	}
	if !request.IsImage {
		return nil, &channelops.Error{Kind: channelops.NotFound, Reason: "message does not contain a downloadable image"}
	}
	if client == nil {
		return nil, unavailable("核心客户端不可用")
	}
	sender := firstNonEmptyString(image.Sender, request.Sender)
	id, newID := image.ID, image.NewID
	if id == 0 && newID == 0 {
		id = request.ID
	}
	if id == 0 && newID == 0 {
		if mediaErr != nil {
			return nil, unavailable(imageDownloadReason(mediaErr))
		}
		return nil, &channelops.Error{Kind: channelops.InvalidArgument, Reason: "image has no message id"}
	}
	if sender == "" {
		if mediaErr != nil {
			return nil, unavailable(imageDownloadReason(mediaErr))
		}
		return nil, &channelops.Error{Kind: channelops.InvalidArgument, Reason: "image has no sender"}
	}
	data, err := client.DownloadImage(ctx, id, newID, sender, uint64(image.Size))
	if err != nil {
		if mediaErr != nil {
			return nil, unavailable(imageDownloadReason(mediaErr))
		}
		return nil, mapCoreError(err)
	}
	return data, nil
}

// DescribeTarget maps a raw WeChat username to the SDK's chat and contact
// vocabulary.
func (b *PluginBackend) DescribeTarget(target string) channelops.TargetInfo {
	info := channelops.TargetInfo{ChatType: channelops.ChatPrivate, Kind: channelops.ContactPersonal}
	switch {
	case strings.HasSuffix(target, "@chatroom"):
		info.ChatType = channelops.ChatGroup
		info.Kind = channelops.ContactRoom
	case strings.HasPrefix(target, "wxid_"), strings.HasPrefix(target, "wx_"):
		info.Kind = channelops.ContactPersonal
	case strings.Contains(target, "@"):
		info.Kind = channelops.ContactOfficial
	}
	return info
}

func receiptOf(receipt core.Receipt) channelops.Receipt {
	return channelops.Receipt{
		ID:         receipt.ID,
		NewID:      receipt.NewID,
		ClientID:   receipt.ClientID,
		CreatedAt:  receipt.CreatedAt,
		ServerTime: receipt.ServerTime,
	}
}

func unavailable(reason string) *channelops.Error {
	return &channelops.Error{Kind: channelops.Unavailable, Reason: reason}
}

func mapCoreError(err error) error {
	if err == nil {
		return nil
	}
	var unknown *core.SendOutcomeUnknownError
	if errors.As(err, &unknown) {
		return &channelops.Error{
			Kind: channelops.Unavailable, OutcomeUnknown: true,
			Reason: "核心发送结果未知", Err: err,
		}
	}
	if core.IsNotLoggedIn(err) {
		return &channelops.Error{
			Kind: channelops.Unavailable, NotLoggedIn: true,
			Reason: "微信尚未登录", Err: err,
		}
	}
	var api *core.APIError
	if errors.As(err, &api) {
		return &channelops.Error{
			Kind:   channelops.Unavailable,
			Reason: fmt.Sprintf("核心拒绝了请求（错误码 %d）", api.Code), Err: err,
		}
	}
	return &channelops.Error{Kind: channelops.Unavailable, Reason: "核心不可用", Err: err}
}

func imageDownloadReason(err error) string {
	if err == nil {
		return "image download failed"
	}
	return "image download failed: " + err.Error()
}

// mergeImage fills empty fields of target from source without overwriting
// values recovered from a higher-priority source.
func mergeImage(target, source *media.Image) {
	if target == nil || source == nil {
		return
	}
	target.URL = firstNonEmptyString(target.URL, source.URL)
	target.ThumbURL = firstNonEmptyString(target.ThumbURL, source.ThumbURL)
	target.FileID = firstNonEmptyString(target.FileID, source.FileID)
	target.Key = firstNonEmptyString(target.Key, source.Key)
	target.ThumbFileID = firstNonEmptyString(target.ThumbFileID, source.ThumbFileID)
	target.ThumbKey = firstNonEmptyString(target.ThumbKey, source.ThumbKey)
	target.MD5 = firstNonEmptyString(target.MD5, source.MD5)
	target.Sender = firstNonEmptyString(target.Sender, source.Sender)
	if target.Size == 0 {
		target.Size = source.Size
	}
	if target.Width == 0 {
		target.Width = source.Width
	}
	if target.Height == 0 {
		target.Height = source.Height
	}
	if target.ID == 0 {
		target.ID = source.ID
	}
	if target.NewID == 0 {
		target.NewID = source.NewID
	}
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
