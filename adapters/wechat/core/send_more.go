package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"strconv"
	"strings"
)

// The methods in this file wrap Core's non-text message endpoints. They are
// used by the host reply dispatcher (AI rich replies) and by plugins that need
// more than text or image. Every method validates the target locally so a
// missing chat id never reaches Core as an opaque failure.

func (c *Client) postJSONSend(ctx context.Context, path string, payload map[string]any) (Receipt, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Receipt{}, err
	}
	body, err := c.postSend(ctx, path, encoded)
	if err != nil {
		return Receipt{}, err
	}
	return parseReceipt(body), nil
}

func (c *Client) postFormSend(ctx context.Context, path string, fields map[string]string) (Receipt, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if err := writer.WriteField(key, value); err != nil {
			return Receipt{}, err
		}
	}
	if err := writer.Close(); err != nil {
		return Receipt{}, err
	}
	response, err := c.postSendContentType(ctx, path, body.Bytes(), writer.FormDataContentType())
	if err != nil {
		return Receipt{}, err
	}
	return parseReceipt(response), nil
}

func requireTarget(target string) error {
	if strings.TrimSpace(target) == "" {
		return errors.New("send target is empty")
	}
	return nil
}

// SendImageURL sends an image Core downloads from a URL. It is the URL form of
// SendImage and exists so replies can reference media without the host holding
// the bytes.
func (c *Client) SendImageURL(ctx context.Context, target, url string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(url) == "" {
		return Receipt{}, errors.New("send image url is empty")
	}
	return c.postFormSend(ctx, "/api/message/image", map[string]string{
		"receiver": target, "image_url": url,
	})
}

// SendFile sends a file by URL. Core downloads the URL itself, so the host
// never has to hold the file bytes.
func (c *Client) SendFile(ctx context.Context, target, name, url string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(url) == "" {
		return Receipt{}, errors.New("send file url is empty")
	}
	if strings.TrimSpace(name) == "" {
		name = "file"
	}
	return c.postFormSend(ctx, "/api/message/file", map[string]string{
		"receiver": target, "name": name, "url": url,
	})
}

// SendVideo sends a video by URL, with an optional cover URL.
func (c *Client) SendVideo(ctx context.Context, target, url, thumbURL string, duration int) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(url) == "" {
		return Receipt{}, errors.New("send video url is empty")
	}
	return c.postFormSend(ctx, "/api/message/video", map[string]string{
		"receiver": target, "video_url": url, "thumb_url": thumbURL,
		"duration": itoa(duration),
	})
}

// SendVoice sends a voice message by URL.
func (c *Client) SendVoice(ctx context.Context, target, url string, duration int, format string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(url) == "" {
		return Receipt{}, errors.New("send voice url is empty")
	}
	return c.postFormSend(ctx, "/api/message/voice", map[string]string{
		"receiver": target, "voice_url": url, "duration": itoa(duration), "format": format,
	})
}

// SendEmoji sends a sticker either by its md5 (already known to Core) or by a
// URL when the host only has the image location.
func (c *Client) SendEmoji(ctx context.Context, target, md5, url string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(md5) == "" && strings.TrimSpace(url) == "" {
		return Receipt{}, errors.New("send emoji needs md5 or url")
	}
	return c.postFormSend(ctx, "/api/message/emoji", map[string]string{
		"receiver": target, "md5": md5, "emoji_url": url,
	})
}

// SendLink sends a link card.
func (c *Client) SendLink(ctx context.Context, target, title, desc, url, thumbURL string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(url) == "" {
		return Receipt{}, errors.New("send link url is empty")
	}
	return c.postJSONSend(ctx, "/api/message/link", map[string]any{
		"receiver": target, "title": title, "desc": desc, "url": url, "thumb_url": thumbURL,
	})
}

// SendCard sends a contact card.
func (c *Client) SendCard(ctx context.Context, target, username, nickname, alias string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(username) == "" {
		return Receipt{}, errors.New("send card needs a username")
	}
	return c.postJSONSend(ctx, "/api/message/card", map[string]any{
		"receiver": target, "card_username": username,
		"card_nickname": nickname, "card_alias": alias,
	})
}

// SendPosition sends a location pin.
func (c *Client) SendPosition(ctx context.Context, target string, lat, lon float64, label, poiName string, scale int) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if scale <= 0 {
		scale = 15
	}
	return c.postJSONSend(ctx, "/api/message/position", map[string]any{
		"receiver": target, "lat": lat, "lon": lon,
		"label": label, "poi_name": poiName, "scale": scale,
	})
}

// SendPat pats one member of the target conversation.
func (c *Client) SendPat(ctx context.Context, target, patted string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(patted) == "" {
		return Receipt{}, errors.New("pat target is empty")
	}
	return c.postJSONSend(ctx, "/api/message/pat", map[string]any{
		"receiver": target, "patted_username": patted,
	})
}

// SendApp sends a raw app message XML payload. Callers are responsible for the
// XML shape; the host only exposes it when an operator enables it.
func (c *Client) SendApp(ctx context.Context, target string, kind int, xml, extendXML string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(xml) == "" {
		return Receipt{}, errors.New("send app xml is empty")
	}
	return c.postJSONSend(ctx, "/api/message/app", map[string]any{
		"receiver": target, "type": kind, "xml": xml, "extend_xml": extendXML,
	})
}

// SendMusic sends a music card from already-known metadata.
func (c *Client) SendMusic(ctx context.Context, target string, payload map[string]any) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	copied := make(map[string]any, len(payload)+1)
	for key, value := range payload {
		copied[key] = value
	}
	copied["receiver"] = target
	return c.postJSONSend(ctx, "/api/message/music", copied)
}

// ForwardMessage forwards an original message XML to a conversation.
func (c *Client) ForwardMessage(ctx context.Context, target, kind, xml string) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if strings.TrimSpace(xml) == "" {
		return Receipt{}, errors.New("forward xml is empty")
	}
	return c.postJSONSend(ctx, "/api/message/forward", map[string]any{
		"receiver": target, "type": kind, "xml": xml,
	})
}

// RevokeMessage recalls one of the bot's own messages.
func (c *Client) RevokeMessage(ctx context.Context, target string, clientID int64, newID uint64, createTime int64) (Receipt, error) {
	if err := requireTarget(target); err != nil {
		return Receipt{}, err
	}
	if clientID == 0 || newID == 0 {
		return Receipt{}, errors.New("revoke needs client_id and new_id")
	}
	return c.postJSONSend(ctx, "/api/message/revoke", map[string]any{
		"receiver": target, "client_id": clientID, "new_id": newID, "create_time": createTime,
	})
}

// itoa renders a positive integer, or "" so the multipart helper drops the
// field entirely rather than sending a meaningless zero.
func itoa(value int) string {
	if value <= 0 {
		return ""
	}
	return strconv.Itoa(value)
}
