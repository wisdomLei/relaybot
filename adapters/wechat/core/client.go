package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"
)

type APIError struct {
	Code    int
	Message string
}

func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Message == "" {
		return fmt.Sprintf("core returned code %d", e.Code)
	}
	return fmt.Sprintf("core returned code %d: %s", e.Code, e.Message)
}

// NotLoggedInError means the Core HTTP service is reachable but no WeChat
// account is currently logged in. It must never trigger a Core restart.
type NotLoggedInError struct {
	Message string
}

func (e *NotLoggedInError) Error() string {
	if e == nil || e.Message == "" {
		return "core is reachable but WeChat is not logged in"
	}
	return "core is reachable but WeChat is not logged in: " + e.Message
}

func IsNotLoggedIn(err error) bool {
	var target *NotLoggedInError
	return errors.As(err, &target)
}

// coreError maps Core's envelope code to an error. Core 1.0.0 uses code -1 for
// every business failure, not just a missing login. Treating them all as
// NotLoggedInError mislabels validation errors such as "refer_id为必填字段" and
// hides the real cause from the panel and the logs.
func coreError(code int, message string) error {
	if code == -1 && notLoggedInMessage(message) {
		return &NotLoggedInError{Message: message}
	}
	return &APIError{Code: code, Message: message}
}

func notLoggedInMessage(message string) bool {
	lower := strings.ToLower(strings.TrimSpace(message))
	if strings.Contains(lower, "not logged") {
		return true
	}
	for _, phrase := range []string{"未登录", "没登录", "请先登录", "登录已失效", "登录失效"} {
		if strings.Contains(message, phrase) {
			return true
		}
	}
	return false
}

type Account struct {
	Username string
	Nickname string
	Online   bool
}

type LoginStatus struct {
	Account Account
	Raw     string
}

type QRCode struct {
	Image []byte
	MIME  string
	Text  string
}

type Receipt struct {
	ID         uint64
	NewID      uint64
	ClientID   string
	CreatedAt  time.Time
	ServerTime time.Time
	Raw        string
}

// SendOutcomeUnknownError means the outbound write may have reached Core, but
// no definitive acknowledgement was received. Callers must never retry it.
type SendOutcomeUnknownError struct {
	Err error
}

func (e *SendOutcomeUnknownError) Error() string {
	if e == nil || e.Err == nil {
		return "core send outcome is unknown"
	}
	return "core send outcome is unknown: " + e.Err.Error()
}

func (e *SendOutcomeUnknownError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type Incoming struct {
	CoreKey       string
	CoreID        string
	CoreNewID     string
	Body          string
	MessageType   string
	Timestamp     time.Time
	ChatType      string
	RoomID        string
	RoomName      string
	SenderID      string
	SenderName    string
	ReceiverID    string
	ReceiverName  string
	Remind        []string
	QuoteSenderID string
	QuoteText     string
	RawJSON       string
}

func (m Incoming) MentionedFor(account Account) bool {
	if account.Username != "" && m.RoomID == "" {
		return true
	}
	if account.Username != "" {
		for _, reminded := range m.Remind {
			if reminded == account.Username {
				return true
			}
		}
	}
	// Deliberately no text fallback: a body that merely contains "@nickname" is
	// not proof the bot was mentioned. Core reports real mentions as wxids in
	// Remind, which cannot be forged by message text.
	return false
}

func (m Incoming) QuotedBotFor(account Account) bool {
	return account.Username != "" && m.QuoteSenderID == account.Username
}

// ContactProfile is the subset of a Core contact record the host uses to
// render names. Core wraps most fields in {"value": "..."} objects.
type ContactProfile struct {
	Username string
	Nickname string
	Remark   string
}

// ChatroomMember is one group member as reported by Core's member listing.
type ChatroomMember struct {
	Username    string
	Nickname    string
	DisplayName string
}

type Client struct {
	baseURL    string
	token      string
	httpClient *http.Client
	stream     *http.Client
}

func NewClient(addr, token string) *Client {
	base := strings.TrimRight(strings.TrimSpace(addr), "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	return &Client{
		baseURL:    base,
		token:      token,
		httpClient: &http.Client{Timeout: 25 * time.Second},
		stream:     &http.Client{},
	}
}

func NewClientWithHTTP(baseURL, token string, regular, stream *http.Client) *Client {
	client := NewClient(baseURL, token)
	if regular != nil {
		client.httpClient = regular
	}
	if stream != nil {
		client.stream = stream
	}
	return client
}

func (c *Client) LoginStatus(ctx context.Context) (LoginStatus, error) {
	body, err := c.rawGet(ctx, "/api/login/status")
	if err != nil {
		return LoginStatus{}, err
	}
	return parseLoginStatus(body), nil
}

// ContactList returns every username Core knows about, including group IDs.
// The response carries IDs only; call ContactProfiles for names.
func (c *Client) ContactList(ctx context.Context) ([]string, error) {
	body, err := c.get(ctx, "/api/contact")
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data []any `json:"data"`
	}
	if err := decodeJSON(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode contact list: %w", err)
	}
	result := make([]string, 0, len(envelope.Data))
	for _, item := range envelope.Data {
		if username := anyString(item); username != "" {
			result = append(result, username)
		}
	}
	return result, nil
}

// ContactProfiles is Core's batch contact lookup (POST /api/contact/detail).
// Core rate-limits this family of endpoints; callers must cache aggressively.
func (c *Client) ContactProfiles(ctx context.Context, usernames []string) ([]ContactProfile, error) {
	if len(usernames) == 0 {
		return nil, nil
	}
	payload, err := json.Marshal(usernames)
	if err != nil {
		return nil, err
	}
	body, err := c.post(ctx, "/api/contact/detail", payload)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data struct {
			ContactList []map[string]any `json:"contact_list"`
		} `json:"data"`
	}
	if err := decodeJSON(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode contact detail: %w", err)
	}
	result := make([]ContactProfile, 0, len(envelope.Data.ContactList))
	for _, item := range envelope.Data.ContactList {
		username := anyString(item["username"])
		if username == "" {
			continue
		}
		result = append(result, ContactProfile{
			Username: username,
			Nickname: anyString(item["nickname"]),
			Remark:   anyString(item["remark"]),
		})
	}
	return result, nil
}

// ChatroomMembers returns the member list of one group, including each
// member's nickname and in-group display name.
func (c *Client) ChatroomMembers(ctx context.Context, chatroom string) ([]ChatroomMember, error) {
	chatroom = strings.TrimSpace(chatroom)
	if chatroom == "" {
		return nil, errors.New("chatroom ID is empty")
	}
	body, err := c.get(ctx, "/api/chatroom/members/"+url.PathEscape(chatroom))
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data struct {
			Result struct {
				List []map[string]any `json:"list"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := decodeJSON(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode chatroom members: %w", err)
	}
	list := envelope.Data.Result.List
	result := make([]ChatroomMember, 0, len(list))
	for _, item := range list {
		username := anyString(item["username"])
		if username == "" {
			continue
		}
		result = append(result, ChatroomMember{
			Username:    username,
			Nickname:    anyString(item["nickname"]),
			DisplayName: anyString(item["display_name"]),
		})
	}
	return result, nil
}

// AddChatroomMembers directly adds members to a small group (under 40 people).
func (c *Client) AddChatroomMembers(ctx context.Context, chatroom string, usernames []string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	usernames, err = requiredUsernames(usernames)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"members": usernames})
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, http.MethodPost, "/api/chatroom/members/"+url.PathEscape(chatroom), payload)
	return err
}

// InviteChatroomMembers sends invitations to a group of 40 or more people;
// the invitee must confirm. Callers fall back to this when direct add fails.
func (c *Client) InviteChatroomMembers(ctx context.Context, chatroom string, usernames []string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	usernames, err = requiredUsernames(usernames)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"members": usernames})
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, http.MethodPost, "/api/chatroom/invite/"+url.PathEscape(chatroom), payload)
	return err
}

// RemoveChatroomMembers removes members from a group. Core requires the bot to
// be the group owner or an admin; the platform enforces that, not this client.
func (c *Client) RemoveChatroomMembers(ctx context.Context, chatroom string, usernames []string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	usernames, err = requiredUsernames(usernames)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"chatroom": chatroom, "usernames": usernames})
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, http.MethodDelete, "/api/chatroom/members", payload)
	return err
}

func (c *Client) SetChatroomAnnouncement(ctx context.Context, chatroom, content string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return errors.New("announcement content is empty")
	}
	payload, err := json.Marshal(map[string]any{"content": content})
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, http.MethodPut, "/api/chatroom/announcement/"+url.PathEscape(chatroom), payload)
	return err
}

func (c *Client) AddChatroomAdmins(ctx context.Context, chatroom string, usernames []string) error {
	return c.chatroomAdmins(ctx, http.MethodPost, chatroom, usernames)
}

func (c *Client) RemoveChatroomAdmins(ctx context.Context, chatroom string, usernames []string) error {
	return c.chatroomAdmins(ctx, http.MethodDelete, chatroom, usernames)
}

func (c *Client) chatroomAdmins(ctx context.Context, method, chatroom string, usernames []string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	usernames, err = requiredUsernames(usernames)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"chatroom": chatroom, "usernames": usernames})
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, method, "/api/chatroom/admins", payload)
	return err
}

func (c *Client) RenameChatroom(ctx context.Context, chatroom, name string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("chatroom name is empty")
	}
	payload, err := json.Marshal(map[string]any{"chatroom": chatroom, "name": name})
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, http.MethodPut, "/api/chatroom/name", payload)
	return err
}

func (c *Client) QuitChatroom(ctx context.Context, chatroom string) error {
	chatroom, err := requiredChatroom(chatroom)
	if err != nil {
		return err
	}
	_, err = c.sendJSON(ctx, http.MethodDelete, "/api/chatroom/quit/"+url.PathEscape(chatroom), nil)
	return err
}

func requiredChatroom(chatroom string) (string, error) {
	chatroom = strings.TrimSpace(chatroom)
	if chatroom == "" {
		return "", errors.New("chatroom ID is empty")
	}
	return chatroom, nil
}

func requiredUsernames(usernames []string) ([]string, error) {
	result := make([]string, 0, len(usernames))
	for _, username := range usernames {
		if username = strings.TrimSpace(username); username != "" {
			result = append(result, username)
		}
	}
	if len(result) == 0 {
		return nil, errors.New("member list is empty")
	}
	return result, nil
}

func (c *Client) Logout(ctx context.Context) error {
	response, err := c.do(ctx, http.MethodDelete, "/api/login", nil, "application/json")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	return checkEnvelope(body)
}

func (c *Client) LoginQRCode(ctx context.Context) (QRCode, error) {
	requestCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	response, err := c.do(requestCtx, http.MethodGet, "/api/login", nil, "application/json, text/event-stream, image/*")
	if err != nil {
		return QRCode{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return QRCode{}, fmt.Errorf("core login QR returned HTTP %d", response.StatusCode)
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if strings.HasPrefix(contentType, "image/") {
		value, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		if err != nil {
			return QRCode{}, err
		}
		return QRCode{Image: value, MIME: contentType}, nil
	}
	if contentType == "application/json" {
		raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		if err != nil {
			return QRCode{}, err
		}
		if json.Valid(raw) {
			return decodeLoginQRPayload(raw)
		}
		return decodeQRCode(raw)
	}
	// The login endpoint is an SSE stream that stays open after the first
	// event. Parse incrementally instead of reading to EOF, otherwise the
	// request blocks until the HTTP client timeout.
	payload, err := firstEventPayload(response.Body, 2<<20)
	if err != nil {
		return QRCode{}, err
	}
	return decodeQRCode(payload)
}

// LoginEvent is one server-sent event from the login stream. Only QR events
// carry a decoded code; other events are delivered with an empty QRCode so
// callers can react to progress without parsing payloads.
type LoginEvent struct {
	Event  string
	QRCode QRCode
}

// StreamLogin keeps the Core login stream open until ctx is cancelled or Core
// closes it. Core completes the WeChat login while the stream is open; closing
// the response after the QR image aborts the scan.
func (c *Client) StreamLogin(ctx context.Context, handler func(LoginEvent)) error {
	response, err := c.do(ctx, http.MethodGet, "/api/login", nil, "text/event-stream")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("core login stream returned HTTP %d", response.StatusCode)
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if strings.HasPrefix(contentType, "image/") {
		value, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		if err != nil {
			return err
		}
		handler(LoginEvent{Event: "qrcode", QRCode: QRCode{Image: value, MIME: contentType, Text: "login"}})
		return nil
	}
	if contentType == "application/json" {
		raw, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
		if err != nil {
			return err
		}
		code, err := decodeLoginQRPayload(raw)
		if err != nil {
			return err
		}
		handler(LoginEvent{Event: "qrcode", QRCode: code})
		return nil
	}
	return readLoginEvents(response.Body, handler)
}

func readLoginEvents(reader io.Reader, handler func(LoginEvent)) error {
	buffered := bufio.NewReaderSize(reader, 64<<10)
	event := ""
	var data bytes.Buffer
	dispatch := func() {
		if data.Len() == 0 {
			event = ""
			return
		}
		payload := bytes.TrimSpace(data.Bytes())
		data.Reset()
		name := event
		event = ""
		if name != "" && !strings.EqualFold(name, "qrcode") {
			return
		}
		code, err := decodeQRCode(payload)
		if err != nil {
			return
		}
		handler(LoginEvent{Event: name, QRCode: code})
	}
	for {
		line, err := buffered.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(trimmed, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
		case strings.HasPrefix(trimmed, "data:"):
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			data.WriteByte('\n')
		case trimmed == "":
			dispatch()
		case strings.HasPrefix(trimmed, "id:"), strings.HasPrefix(trimmed, "retry:"), strings.HasPrefix(trimmed, ":"):
			// SSE metadata or comment.
		default:
			data.WriteString(trimmed)
			data.WriteByte('\n')
		}
		if err != nil {
			dispatch()
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func (c *Client) StreamMessages(ctx context.Context, handler func(Incoming)) error {
	response, err := c.do(ctx, http.MethodGet, "/api/message/sync", nil, "text/event-stream")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		limited, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("core sync returned HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(limited)))
	}
	contentType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	seen := make(map[string]struct{})
	deliver := func(message Incoming) {
		key := message.CoreKey
		if key == "" {
			key = message.CoreNewID
		}
		if key == "" {
			key = message.CoreID
		}
		if key != "" {
			if _, duplicate := seen[key]; duplicate {
				return
			}
			seen[key] = struct{}{}
		}
		handler(message)
	}
	if strings.Contains(contentType, "application/json") {
		value, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			return err
		}
		return processSyncPayload(value, deliver)
	}
	return readEventStream(response.Body, 2<<20, func(payload []byte) error {
		return processSyncPayload(payload, deliver)
	})
}

func (c *Client) SendText(ctx context.Context, target, text string, mentions []string) (Receipt, error) {
	if strings.TrimSpace(target) == "" {
		return Receipt{}, errors.New("send target is empty")
	}
	if strings.TrimSpace(text) == "" {
		return Receipt{}, errors.New("send text is empty")
	}
	payload := map[string]any{
		"content":  text,
		"receiver": target,
		"remind":   strings.Join(mentions, ","),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Receipt{}, err
	}
	body, err := c.postSend(ctx, "/api/message/text", encoded)
	if err != nil {
		return Receipt{}, err
	}
	return parseReceipt(body), nil
}

// QuoteRefer carries the quoted message's identity. Core 1.0.0 accepts only the
// flat refer_id (NewID) on POST /api/message/quote and rebuilds the refermsg
// itself, so only these five fields are needed.
type QuoteRefer struct {
	Type        int32
	NewID       uint64
	FromUser    string
	DisplayName string
	Content     string
}

// ReferFor builds the refer block that points at an inbound message. NewID is
// Core's new_id for that message.
func ReferFor(message Incoming) QuoteRefer {
	refer := QuoteRefer{
		Type:        messageTypeCode(message.MessageType),
		NewID:       parseUint(message.CoreNewID),
		FromUser:    message.SenderID,
		DisplayName: message.SenderName,
		Content:     strings.TrimSpace(message.Body),
	}
	if strings.TrimSpace(message.RawJSON) != "" {
		var raw struct {
			Content struct {
				Value string `json:"value"`
			} `json:"content"`
			ID     uint64 `json:"id"`
			NewID  uint64 `json:"new_id"`
			Sender struct {
				Value string `json:"value"`
			} `json:"sender"`
			Type int32 `json:"type"`
		}
		if err := json.Unmarshal([]byte(message.RawJSON), &raw); err == nil {
			if raw.Type != 0 {
				refer.Type = raw.Type
			}
			if refer.NewID == 0 {
				refer.NewID = raw.NewID
			}
			if refer.NewID == 0 {
				refer.NewID = raw.ID
			}
			if raw.Sender.Value != "" {
				refer.FromUser = raw.Sender.Value
			}
			if refer.Content == "" {
				refer.Content = strings.TrimSpace(raw.Content.Value)
			}
		}
	}
	if refer.NewID == 0 {
		refer.NewID = parseUint(message.CoreID)
	}
	if refer.Type == 0 {
		refer.Type = 1
	}
	if refer.FromUser == "" {
		refer.FromUser = message.SenderID
	}
	if refer.DisplayName == "" {
		refer.DisplayName = refer.FromUser
	}
	return refer
}

// SendQuote posts a text message that quotes an earlier message.
func (c *Client) SendQuote(ctx context.Context, target, text string, refer QuoteRefer) (Receipt, error) {
	if strings.TrimSpace(target) == "" {
		return Receipt{}, errors.New("send target is empty")
	}
	if strings.TrimSpace(text) == "" {
		return Receipt{}, errors.New("send text is empty")
	}
	if refer.NewID == 0 {
		return Receipt{}, errors.New("quoted message id is empty")
	}
	// Core 1.0.0 replaced the nested refer block with a required flat
	// refer_id (the quoted message's new_id). Sending the old shape fails
	// validation with "refer_id为必填字段".
	payload := map[string]any{
		"receiver": target,
		"content":  text,
		"refer_id": refer.NewID,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return Receipt{}, err
	}
	body, err := c.postSend(ctx, "/api/message/quote", encoded)
	if err != nil {
		return Receipt{}, err
	}
	return parseReceipt(body), nil
}

func messageTypeCode(label string) int32 {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "text":
		return 1
	case "image":
		return 3
	case "file":
		return 6
	case "voice":
		return 34
	case "video":
		return 43
	case "emoji":
		return 47
	case "location":
		return 48
	case "app":
		return 49
	}
	parsed, _ := strconv.ParseInt(strings.TrimSpace(label), 10, 32)
	return int32(parsed)
}

func parseUint(text string) uint64 {
	parsed, _ := strconv.ParseUint(strings.TrimSpace(text), 10, 64)
	return parsed
}

// SendImage posts an image as multipart/form-data. Core accepts either a file
// or a URL; the host always sends the bytes it already has so the image does
// not have to be reachable from Core.
func (c *Client) SendImage(ctx context.Context, target string, data []byte, name string) (Receipt, error) {
	if strings.TrimSpace(target) == "" {
		return Receipt{}, errors.New("send target is empty")
	}
	if len(data) == 0 {
		return Receipt{}, errors.New("send image is empty")
	}
	if len(data) > 20<<20 {
		return Receipt{}, errors.New("send image is too large")
	}
	if strings.TrimSpace(name) == "" {
		name = "image.png"
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("receiver", target); err != nil {
		return Receipt{}, err
	}
	part, err := writer.CreateFormFile("file", safeMediaName(name))
	if err != nil {
		return Receipt{}, err
	}
	if _, err := part.Write(data); err != nil {
		return Receipt{}, err
	}
	if err := writer.Close(); err != nil {
		return Receipt{}, err
	}
	response, err := c.postSendContentType(ctx, "/api/message/image", body.Bytes(), writer.FormDataContentType())
	if err != nil {
		return Receipt{}, err
	}
	return parseReceipt(response), nil
}

// DownloadImage retrieves one complete image by message metadata. Core embeds
// the bytes in the JSON envelope as an integer array (or, on some builds, a
// base64 string); both forms are accepted.
func (c *Client) DownloadImage(ctx context.Context, id, newID uint64, sender string, size uint64) ([]byte, error) {
	if id == 0 && newID == 0 {
		return nil, errors.New("download image needs a message id")
	}
	if strings.TrimSpace(sender) == "" {
		return nil, errors.New("download image needs a sender")
	}
	payload, err := json.Marshal(map[string]any{
		"id": id, "new_id": newID, "sender": sender, "size": size,
	})
	if err != nil {
		return nil, err
	}
	body, err := c.post(ctx, "/api/message/download/image", payload)
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Data struct {
			Chunk struct {
				Data json.RawMessage `json:"data"`
				Size int             `json:"size"`
			} `json:"chunk"`
			Size      uint64 `json:"size"`
			ChunkSize int    `json:"chunk_size"`
		} `json:"data"`
	}
	if err := decodeJSON(body, &envelope); err != nil {
		return nil, fmt.Errorf("decode download image response: %w", err)
	}
	data, err := decodeBuffer(envelope.Data.Chunk.Data)
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, errors.New("core returned an empty image")
	}
	if len(data) > 20<<20 {
		return nil, errors.New("downloaded image is too large")
	}
	if total := envelope.Data.Size; total > 0 && uint64(len(data)) < total {
		return nil, fmt.Errorf("core returned an incomplete image: got %d of %d bytes", len(data), total)
	}
	return data, nil
}

func (c *Client) Ping(ctx context.Context) error {
	return c.Probe(ctx)
}

// DownloadCDNImage asks Core to download and decrypt a WeChat 4.x CDN image.
// WeChat 4.x image XML identifies media by an opaque file id plus an AES key
// instead of an HTTP URL. The size parameter is deliberately omitted: the XML
// length is the original size, while Core compares it against the decrypted
// byte count and rejects a mismatch.
func (c *Client) DownloadCDNImage(ctx context.Context, fileID, key string) ([]byte, string, error) {
	fileID = strings.TrimSpace(fileID)
	key = strings.TrimSpace(key)
	if fileID == "" {
		return nil, "", errors.New("cdn download needs a file id")
	}
	if key == "" {
		return nil, "", errors.New("cdn download needs a key")
	}
	query := url.Values{}
	query.Set("id", fileID)
	query.Set("key", key)
	response, err := c.do(ctx, http.MethodGet, "/api/cdn/download/image?"+query.Encode(), nil, "image/*,application/octet-stream")
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 20<<20+1))
	if err != nil {
		return nil, "", fmt.Errorf("read cdn image: %w", err)
	}
	if len(body) > 20<<20 {
		return nil, "", errors.New("downloaded image is too large")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, "", fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	// Core reports business errors as a JSON envelope, sometimes with HTTP 200.
	if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '{' {
		var envelope struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(trimmed, &envelope) == nil && envelope.Code != 0 {
			return nil, "", &APIError{Code: envelope.Code, Message: envelope.Message}
		}
	}
	if len(body) == 0 {
		return nil, "", errors.New("core returned an empty image")
	}
	contentType := http.DetectContentType(body)
	if !strings.HasPrefix(contentType, "image/") {
		return nil, "", errors.New("cdn download did not return an image")
	}
	return body, contentType, nil
}

// Probe checks HTTP reachability only. Core intentionally answers login status
// with an application-level code while logged out; that still proves the
// process is alive and must not be treated as a crash.
func (c *Client) Probe(ctx context.Context) error {
	response, err := c.do(ctx, http.MethodGet, "/api/login/status", nil, "application/json")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("core probe returned HTTP %d", response.StatusCode)
	}
	return nil
}

func (c *Client) rawGet(ctx context.Context, path string) ([]byte, error) {
	response, err := c.do(ctx, http.MethodGet, path, nil, "application/json")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	return body, nil
}

func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	response, err := c.do(ctx, http.MethodGet, path, nil, "application/json")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	if err := checkEnvelope(body); err != nil {
		return nil, err
	}
	return body, nil
}

func (c *Client) postSend(ctx context.Context, path string, payload []byte) ([]byte, error) {
	return c.postSendContentType(ctx, path, payload, "application/json")
}

func (c *Client) postSendContentType(ctx context.Context, path string, payload []byte, contentType string) ([]byte, error) {
	response, err := c.doWithContentType(ctx, http.MethodPost, path, payload, contentType, "application/json")
	if err != nil {
		return nil, &SendOutcomeUnknownError{Err: err}
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, &SendOutcomeUnknownError{Err: err}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if response.StatusCode >= 500 || response.StatusCode == http.StatusRequestTimeout ||
			response.StatusCode == http.StatusTooManyRequests {
			return nil, &SendOutcomeUnknownError{
				Err: fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body)),
			}
		}
		return nil, fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	if err := checkEnvelope(body); err != nil {
		return nil, err
	}
	return body, nil
}

// post is a non-send POST: failures are safe to retry by the caller.
func (c *Client) post(ctx context.Context, path string, payload []byte) ([]byte, error) {
	return c.sendJSON(ctx, http.MethodPost, path, payload)
}

// sendJSON is the generic non-send request helper. It deliberately does not
// map transport failures to SendOutcomeUnknownError: a failed group management
// call can be retried after the caller inspects the error.
func (c *Client) sendJSON(ctx context.Context, method, path string, payload []byte) ([]byte, error) {
	response, err := c.do(ctx, method, path, payload, "application/json")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("core HTTP %d: %s", response.StatusCode, compact(body))
	}
	if err := checkEnvelope(body); err != nil {
		return nil, err
	}
	return body, nil
}

func (c *Client) do(ctx context.Context, method, path string, payload []byte, accept string) (*http.Response, error) {
	contentType := ""
	if payload != nil {
		contentType = "application/json"
	}
	return c.doWithContentType(ctx, method, path, payload, contentType, accept)
}

func (c *Client) doWithContentType(ctx context.Context, method, path string, payload []byte, contentType, accept string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", accept)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	client := c.httpClient
	if strings.Contains(accept, "event-stream") {
		client = c.stream
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	return response, nil
}

func safeMediaName(value string) string {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "\\", "_")
	value = strings.ReplaceAll(value, "/", "_")
	value = strings.ReplaceAll(value, "\x00", "")
	if value == "" {
		return "image.png"
	}
	if len(value) > 120 {
		value = value[:120]
	}
	return value
}

func decodeBuffer(raw json.RawMessage) ([]byte, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, nil
	}
	// Core serializes the byte slice as a JSON array of integers, but some
	// builds round-trip through interface{} and emit floats (e.g. 12.0).
	// Decode with UseNumber so both forms are accepted.
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var numbers []any
	if err := decoder.Decode(&numbers); err == nil {
		result := make([]byte, len(numbers))
		for index, value := range numbers {
			number, ok := value.(json.Number)
			if !ok {
				return nil, errors.New("unsupported image chunk encoding")
			}
			parsed, parseErr := strconv.ParseFloat(number.String(), 64)
			if parseErr != nil || parsed != math.Trunc(parsed) || parsed < 0 || parsed > 255 {
				return nil, errors.New("invalid image byte in Core response")
			}
			result[index] = byte(parsed)
		}
		return result, nil
	}
	var encoded string
	if err := json.Unmarshal(raw, &encoded); err == nil {
		decoded, decodeErr := base64.StdEncoding.DecodeString(encoded)
		if decodeErr != nil {
			return nil, fmt.Errorf("decode image base64: %w", decodeErr)
		}
		return decoded, nil
	}
	return nil, errors.New("unsupported image chunk encoding")
}

func checkEnvelope(body []byte) error {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nil
	}
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil
	}
	if envelope.Code != 0 {
		return coreError(envelope.Code, envelope.Message)
	}
	return nil
}

func parseLoginStatus(body []byte) LoginStatus {
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	status := LoginStatus{Raw: compact(body)}
	if err := decodeJSON(body, &envelope); err != nil || len(envelope.Data) == 0 {
		return status
	}
	var data any
	if err := decodeJSON(envelope.Data, &data); err != nil {
		return status
	}
	switch value := data.(type) {
	case string:
		status.Account.Online = explicitlyOnline(value, false)
	case map[string]any:
		status.Account.Username = firstString(value, "username", "wxid", "user_name", "userName")
		status.Account.Nickname = firstString(value, "nickname", "nick_name", "nickName", "display_name", "displayName")
		if user, ok := value["user"].(map[string]any); ok {
			if status.Account.Username == "" {
				status.Account.Username = firstString(user, "username", "wxid", "user_name", "userName")
			}
			if status.Account.Nickname == "" {
				status.Account.Nickname = firstString(user, "nickname", "name", "display_name")
			}
		}
		status.Account.Online = loginStatusOnline(value, status.Account.Username)
	case bool:
		status.Account.Online = value
	}
	return status
}

func loginStatusOnline(value map[string]any, username string) bool {
	negative := false
	for _, key := range []string{"status", "state", "message"} {
		if text, ok := value[key].(string); ok {
			lower := strings.ToLower(strings.TrimSpace(text))
			if strings.Contains(lower, "未登录") || strings.Contains(lower, "offline") ||
				strings.Contains(lower, "off-line") || lower == "登录失败" {
				negative = true
			}
			if explicitlyOnline(text, false) {
				return true
			}
		}
	}
	for _, key := range []string{"logged_in", "loggedIn", "online", "is_login", "isLogin"} {
		if raw, exists := value[key]; exists {
			switch typed := raw.(type) {
			case bool:
				return typed
			case float64:
				return typed != 0
			case string:
				if explicit, ok := explicitOnlineValue(typed); ok {
					return explicit
				}
			}
		}
	}
	if negative {
		return false
	}
	return validAccountUsername(username)
}

func explicitlyOnline(value string, fallback bool) bool {
	if explicit, ok := explicitOnlineValue(value); ok {
		return explicit
	}
	return fallback
}

func explicitOnlineValue(value string) (bool, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return false, false
	}
	for _, marker := range []string{"未登录", "offline", "off-line", "logged_out", "loggedout"} {
		if strings.Contains(value, strings.ToLower(marker)) {
			return false, true
		}
	}
	for _, marker := range []string{"已登录", "在线", "online", "logged_in", "loggedin"} {
		if strings.Contains(value, strings.ToLower(marker)) {
			return true, true
		}
	}
	switch value {
	case "true", "1", "yes":
		return true, true
	case "false", "0", "no":
		return false, true
	default:
		return false, false
	}
}

func validAccountUsername(value string) bool {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "online", "offline", "true", "false", "1", "0", "ok", "success",
		"logged_in", "loggedin", "登录", "已登录", "未登录", "在线", "离线":
		return false
	}
	return strings.HasPrefix(value, "wxid_") ||
		(len(value) >= 5 && !strings.ContainsAny(value, " \t\r\n，。！？"))
}

func firstString(value map[string]any, keys ...string) string {
	for _, key := range keys {
		if text := anyString(value[key]); text != "" {
			return text
		}
	}
	return ""
}

func anyString(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case map[string]any:
		return firstString(typed, "value", "username", "wxid", "name", "nickname", "text", "content")
	default:
		return ""
	}
}

func parseReceipt(body []byte) Receipt {
	receipt := Receipt{Raw: compact(body)}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := decodeJSON(body, &envelope); err != nil {
		return receipt
	}
	var data map[string]any
	if len(envelope.Data) == 0 || decodeJSON(envelope.Data, &data) != nil {
		var direct map[string]any
		if decodeJSON(body, &direct) == nil {
			data = direct
		}
	}
	if data == nil {
		return receipt
	}
	if list, ok := data["list"].([]any); ok && len(list) > 0 {
		if first, ok := list[0].(map[string]any); ok {
			data = first
		}
	}
	receipt.ID = anyUint(data["id"])
	receipt.NewID = anyUint(data["new_id"])
	if receipt.NewID == 0 {
		receipt.NewID = anyUint(data["newId"])
	}
	receipt.ClientID = anyString(data["client_id"])
	if receipt.ClientID == "" {
		receipt.ClientID = anyString(data["clientId"])
	}
	receipt.CreatedAt = anyTime(data["create_time"])
	receipt.ServerTime = anyTime(data["server_time"])
	return receipt
}

func anyUint(value any) uint64 {
	text := anyString(value)
	parsed, _ := strconv.ParseUint(text, 10, 64)
	return parsed
}

func anyTime(value any) time.Time {
	text := anyString(value)
	seconds, err := strconv.ParseInt(text, 10, 64)
	if err != nil || seconds <= 0 {
		return time.Time{}
	}
	if seconds > 1_000_000_000_000 {
		return time.UnixMilli(seconds)
	}
	return time.Unix(seconds, 0)
}

func processSyncPayload(payload []byte, handler func(Incoming)) error {
	payload = bytes.TrimSpace(payload)
	if len(payload) == 0 {
		return nil
	}
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := decodeJSON(payload, &envelope); err != nil {
		return fmt.Errorf("decode sync payload: %w", err)
	}
	if envelope.Code != 0 {
		return coreError(envelope.Code, envelope.Message)
	}
	raw := envelope.Data
	if len(raw) == 0 {
		raw = payload
	}
	var value any
	if err := decodeJSON(raw, &value); err != nil {
		return fmt.Errorf("decode sync data: %w", err)
	}
	candidates := findMessages(value, 0)
	for _, candidate := range candidates {
		message, err := parseIncoming(candidate)
		if err != nil {
			continue
		}
		handler(message)
	}
	return nil
}

func findMessages(value any, depth int) []map[string]any {
	if depth > 5 || value == nil {
		return nil
	}
	switch typed := value.(type) {
	case string:
		var decoded any
		if decodeJSON([]byte(typed), &decoded) == nil {
			return findMessages(decoded, depth+1)
		}
		return nil
	case []any:
		var result []map[string]any
		for _, item := range typed {
			result = append(result, findMessages(item, depth+1)...)
		}
		return result
	case map[string]any:
		if _, hasContent := typed["content"]; hasContent {
			if _, hasID := typed["id"]; hasID {
				return []map[string]any{typed}
			}
			if _, hasNewID := typed["new_id"]; hasNewID {
				return []map[string]any{typed}
			}
		}
		var result []map[string]any
		for _, key := range []string{"new_message", "newMessage", "new_messages", "messages"} {
			if nested, exists := typed[key]; exists {
				result = append(result, findMessages(nested, depth+1)...)
			}
		}
		if len(result) > 0 {
			return result
		}
		for _, key := range []string{"data", "message", "result"} {
			if nested, exists := typed[key]; exists {
				result = append(result, findMessages(nested, depth+1)...)
			}
		}
		return result
	}
	return nil
}

func parseIncoming(value map[string]any) (Incoming, error) {
	rawBytes, err := json.Marshal(value)
	if err != nil {
		return Incoming{}, err
	}
	content := anyString(value["content"])
	if content == "" {
		content = anyString(value["push_content"])
	}
	coreID := anyString(value["id"])
	newID := anyString(value["new_id"])
	if newID == "" {
		newID = anyString(value["newId"])
	}
	key := newID
	if key == "" {
		key = coreID
	}
	if key == "" {
		sum := sha256.Sum256(rawBytes)
		key = "raw:" + hex.EncodeToString(sum[:])
	}
	sender := value["sender"]
	receiver := value["receiver"]
	member := value["member"]
	senderID := anyString(sender)
	senderName := anyString(value["sender_name"])
	if mapValue, ok := sender.(map[string]any); ok {
		if senderName == "" {
			senderName = firstString(mapValue, "nickname", "name", "display_name")
		}
		if senderID == "" {
			senderID = firstString(mapValue, "username", "wxid", "value", "id")
		}
	}
	if memberMap, ok := member.(map[string]any); ok {
		if memberName := firstString(memberMap, "display_name", "nickname", "name"); memberName != "" {
			senderName = memberName
		}
		if memberID := firstString(memberMap, "username", "wxid", "id"); memberID != "" {
			senderID = memberID
		}
	}
	receiverID := anyString(receiver)
	receiverName := anyString(value["receiver_name"])
	if mapValue, ok := receiver.(map[string]any); ok {
		if receiverName == "" {
			receiverName = firstString(mapValue, "nickname", "name", "display_name")
		}
		if receiverID == "" {
			receiverID = firstString(mapValue, "username", "wxid", "value", "id")
		}
	}
	roomID := anyString(value["room_id"])
	if roomID == "" && (strings.HasSuffix(receiverID, "@chatroom") || strings.Contains(receiverID, "@chatroom")) {
		roomID = receiverID
	}
	if roomID == "" && strings.Contains(senderID, "@chatroom") {
		roomID = senderID
	}
	roomName := anyString(value["room_name"])
	if roomName == "" {
		roomName = anyString(value["chatroom_name"])
	}
	if roomName == "" && roomID != "" && receiverID == roomID {
		// Core exposes the conversation display name as receiver_name for group
		// messages. It is the only nickname source when room_name is absent.
		roomName = receiverName
	}
	chatType := "private"
	if roomID != "" {
		chatType = "group"
		if senderID == roomID {
			senderID = ""
		}
	}
	if senderID == "" && chatType == "group" {
		senderID = anyString(value["from"])
	}
	if chatType == "group" {
		if rest, sender, ok := splitGroupSenderPrefix(content, senderID); ok {
			content = rest
			if senderID == "" {
				senderID = sender
			}
		} else if senderID == "" {
			// Some bridges (a QQ relay, for example) prefix the content with
			// their own account name instead of a wxid. Keep it for display
			// only: it belongs to the bridge, not to the person, so it must
			// never become SenderID and grant permissions.
			if rest, sender, ok := splitBridgeSenderPrefix(content); ok {
				content = rest
				if senderName == "" {
					senderName = sender
				}
			}
		}
	}
	// The quoted sender is read before the title replaces the body: Core emits
	// quote replies as appmsg XML with no top-level quote field, and the router
	// needs <refermsg><chatusr> to recognise that the bot's own message was
	// quoted.
	quoteSender, quoteText := quoteFields(value)
	if quoteSender == "" {
		if sender, text := referMsgQuote(content); sender != "" {
			quoteSender = sender
			if quoteText == "" {
				quoteText = text
			}
		}
	}
	// A quoted reply arrives as an appmsg whose <title> is the text the user
	// typed. Without this, the router only sees raw XML and cannot match
	// keywords or slash commands.
	if title := extractAppMsgTitle(content); title != "" {
		content = title
	}
	remind := anyStrings(value["remind"])
	if len(remind) == 0 {
		// Core does not always fill remind; an @mention is then only visible as
		// <atuserlist> inside source. It is written by the platform, so unlike
		// "@nickname" in the text it is still trustworthy evidence.
		remind = atUserList(value["source"])
	}
	return Incoming{
		CoreKey:       key,
		CoreID:        coreID,
		CoreNewID:     newID,
		Body:          content,
		MessageType:   messageType(value["type"]),
		Timestamp:     anyTime(value["create_time"]),
		ChatType:      chatType,
		RoomID:        roomID,
		RoomName:      roomName,
		SenderID:      senderID,
		SenderName:    senderName,
		ReceiverID:    receiverID,
		ReceiverName:  receiverName,
		Remind:        remind,
		QuoteSenderID: quoteSender,
		QuoteText:     quoteText,
		RawJSON:       string(rawBytes),
	}, nil
}

// referMsgQuote reads the quoted sender and text from a quote reply's embedded
// <refermsg> element. Core does not expose the quote as a top-level JSON field,
// so <chatusr> is the only place the quoted wxid appears; without it the router
// cannot tell that the bot's own message was quoted.
func referMsgQuote(content string) (string, string) {
	content = strings.TrimSpace(content)
	lower := strings.ToLower(content)
	if !strings.Contains(lower, "<refermsg") {
		if !strings.Contains(lower, "&lt;refermsg") {
			return "", ""
		}
		unescaped := strings.TrimSpace(html.UnescapeString(content))
		if !strings.Contains(strings.ToLower(unescaped), "<refermsg") {
			return "", ""
		}
		content = unescaped
		lower = strings.ToLower(content)
	}
	start := strings.Index(lower, "<refermsg")
	end := strings.Index(lower[start:], "</refermsg>")
	if end < 0 {
		return "", ""
	}
	var parsed struct {
		ChatUser string `xml:"chatusr"`
		FromUser string `xml:"fromusr"`
		Content  struct {
			Text string `xml:",chardata"`
		} `xml:"content"`
	}
	element := content[start : start+end+len("</refermsg>")]
	if err := xml.Unmarshal([]byte(element), &parsed); err != nil {
		return "", ""
	}
	sender := strings.TrimSpace(parsed.ChatUser)
	if sender == "" {
		// In a group <fromusr> is the room, never a person.
		if from := strings.TrimSpace(parsed.FromUser); from != "" && !strings.Contains(from, "@chatroom") {
			sender = from
		}
	}
	return sender, strings.TrimSpace(parsed.Content.Text)
}

// extractAppMsgTitle returns the visible text of an appmsg payload. Quoted
// replies (type 57) put the user's own text in <appmsg><title>, and the quote
// itself stays available in RawJSON for media parsing.
func extractAppMsgTitle(content string) string {
	content = strings.TrimSpace(content)
	if !strings.Contains(content, "<appmsg") {
		return ""
	}
	var parsed struct {
		AppMsg struct {
			Title string `xml:"title"`
		} `xml:"appmsg"`
	}
	if err := xml.Unmarshal([]byte(content), &parsed); err != nil {
		return ""
	}
	return strings.TrimSpace(parsed.AppMsg.Title)
}

// atUserList extracts the wxids of a message's <atuserlist>. Core reports real
// @mentions here even when the top-level remind field is empty; the content is
// produced by the platform and cannot be forged by message text.
func atUserList(value any) []string {
	source, ok := value.(string)
	if !ok || !strings.Contains(source, "<atuserlist") {
		return nil
	}
	var parsed struct {
		AtUserList string `xml:"atuserlist"`
	}
	if err := xml.Unmarshal([]byte(source), &parsed); err != nil {
		return nil
	}
	var ids []string
	for _, part := range strings.FieldsFunc(parsed.AtUserList, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	}) {
		if id := strings.TrimSpace(part); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// splitGroupSenderPrefix removes the wxid prefix that Core puts in front of
// group message content. The prefix is not part of the message and would
// otherwise hide a leading @mention or slash command from the router.
// SplitSenderPrefix splits the "account: text" form some bridges use for group
// frames. It is exported for the host, which can resolve the candidate against
// the room roster when Core names the room instead of the author.
func SplitSenderPrefix(body string) (rest, candidate string, ok bool) {
	return splitSenderPrefix(body)
}

// RawContent returns the content text as it arrived in the Core frame. Parsing
// may already have reduced the body to an appmsg title or quote text, and a
// relay prefix only survives in the raw form.
func RawContent(rawJSON string) string {
	var value map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &value); err != nil {
		return ""
	}
	return anyString(value["content"])
}

func splitGroupSenderPrefix(body, senderID string) (string, string, bool) {
	rest, candidate, ok := splitSenderPrefix(body)
	if !ok {
		return body, "", false
	}
	if senderID != "" {
		if candidate != senderID {
			return body, "", false
		}
	} else if !strings.HasPrefix(strings.ToLower(candidate), "wxid_") {
		return body, "", false
	}
	return rest, candidate, true
}

// splitBridgeSenderPrefix accepts a non-wxid account name such as qq_10580 that
// a relay writes in front of the content. It is only used to show the origin
// in the UI; the caller keeps SenderID empty.
func splitBridgeSenderPrefix(body string) (string, string, bool) {
	rest, candidate, ok := splitSenderPrefix(body)
	if !ok || !looksLikeBridgeAccount(candidate) {
		return body, "", false
	}
	return rest, candidate, true
}

// looksLikeBridgeAccount keeps ordinary text such as "注意: 你好" from being
// mistaken for a sender prefix: a bridge account is ASCII, has no spaces and
// contains at least one digit.
func looksLikeBridgeAccount(candidate string) bool {
	if candidate == "" || len(candidate) > 64 {
		return false
	}
	digits := false
	for _, r := range candidate {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '_', r == '-', r == '.', r == '@':
		case r >= '0' && r <= '9':
			digits = true
		default:
			return false
		}
	}
	return digits
}

func splitSenderPrefix(body string) (string, string, bool) {
	colon := strings.IndexByte(body, ':')
	if colon <= 0 || colon > 128 {
		return body, "", false
	}
	candidate := strings.TrimSpace(body[:colon])
	after := body[colon+1:]
	if after == "" {
		return body, "", false
	}
	if after[0] != ' ' && after[0] != 9 && after[0] != 10 && after[0] != 13 {
		return body, "", false
	}
	rest := strings.TrimSpace(after)
	if rest == "" {
		return body, "", false
	}
	return rest, candidate, true
}

func quoteFields(value map[string]any) (string, string) {
	for _, key := range []string{"quote", "quoted", "refer", "refermsg", "reference"} {
		raw, exists := value[key]
		if !exists {
			continue
		}
		switch typed := raw.(type) {
		case map[string]any:
			sender := firstString(typed, "sender", "username", "wxid", "from")
			if nested, ok := typed["sender"].(map[string]any); ok {
				sender = firstString(nested, "username", "wxid", "value")
			}
			text := firstString(typed, "content", "text", "display_name")
			return sender, text
		case string:
			return "", typed
		}
	}
	return "", ""
}

func anyStrings(value any) []string {
	switch typed := value.(type) {
	case string:
		return strings.FieldsFunc(typed, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '\t'
		})
	case []any:
		var result []string
		for _, item := range typed {
			if text := anyString(item); text != "" {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func messageType(value any) string {
	text := strings.ToLower(anyString(value))
	switch text {
	case "1", "text":
		return "text"
	case "3", "image":
		return "image"
	case "34", "voice":
		return "voice"
	case "43", "video":
		return "video"
	case "47", "emoji":
		return "emoji"
	case "48", "location":
		return "location"
	case "49", "app":
		return "app"
	case "6", "file":
		return "file"
	default:
		if text == "" {
			return "text"
		}
		return text
	}
}

func firstEventPayload(reader io.Reader, limit int64) ([]byte, error) {
	buffered := bufio.NewReaderSize(io.LimitReader(reader, limit), 64<<10)
	var plain bytes.Buffer
	for {
		line, err := buffered.ReadString('\n')
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(trimmed, "data:"):
			value := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
			if value != "" {
				// The QR endpoint sends a single data line and then keeps the
				// stream open; return as soon as it arrives.
				return []byte(value), nil
			}
		case trimmed == "", strings.HasPrefix(trimmed, ":"), strings.HasPrefix(trimmed, "event:"),
			strings.HasPrefix(trimmed, "id:"), strings.HasPrefix(trimmed, "retry:"):
			// SSE framing or comment; ignore.
		default:
			plain.WriteString(trimmed)
			plain.WriteByte('\n')
		}
		if err != nil {
			if plain.Len() > 0 {
				return bytes.TrimSpace(plain.Bytes()), nil
			}
			if errors.Is(err, io.EOF) {
				return nil, errors.New("login stream did not provide a QR payload")
			}
			return nil, err
		}
	}
}

func readEventStream(reader io.Reader, maxEvent int64, handler func([]byte) error) error {
	buffered := bufio.NewReaderSize(reader, 64<<10)
	var data bytes.Buffer
	for {
		line, err := buffered.ReadString('\n')
		if len(line) > 0 {
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(trimmed, "data:"):
				value := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if int64(data.Len()+len(value)+1) > maxEvent {
					return errors.New("core event exceeds size limit")
				}
				data.WriteString(value)
				data.WriteByte('\n')
			case trimmed == "":
				if data.Len() > 0 {
					payload := bytes.TrimSpace(data.Bytes())
					data.Reset()
					if len(payload) > 0 {
						if handlerErr := handler(append([]byte(nil), payload...)); handlerErr != nil {
							return handlerErr
						}
					}
				}
			case strings.HasPrefix(trimmed, "{"):
				if handlerErr := handler([]byte(trimmed)); handlerErr != nil {
					return handlerErr
				}
			}
		}
		if err != nil {
			if data.Len() > 0 {
				payload := bytes.TrimSpace(data.Bytes())
				if handlerErr := handler(append([]byte(nil), payload...)); handlerErr != nil {
					return handlerErr
				}
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func decodeQRCode(payload []byte) (QRCode, error) {
	text := strings.TrimSpace(string(payload))
	var decoded any
	if json.Unmarshal(payload, &decoded) == nil {
		text = extractQRText(decoded)
	}
	text = unwrapQRServiceURL(text)
	if text == "" {
		return QRCode{}, errors.New("core returned an empty QR payload")
	}
	if strings.HasPrefix(strings.ToLower(text), "data:image/") {
		parts := strings.SplitN(text, ",", 2)
		if len(parts) == 2 {
			image, err := base64.StdEncoding.DecodeString(parts[1])
			if err == nil {
				mimeType := strings.TrimSuffix(strings.TrimPrefix(parts[0], "data:"), ";base64")
				return QRCode{Image: image, MIME: mimeType, Text: "login"}, nil
			}
		}
	}
	if decodedImage, mimeType, ok := decodeImageString(text); ok {
		return QRCode{Image: decodedImage, MIME: mimeType, Text: "login"}, nil
	}
	image, err := qrcode.Encode(text, qrcode.Medium, 320)
	if err != nil {
		return QRCode{}, fmt.Errorf("render login QR: %w", err)
	}
	return QRCode{Image: image, MIME: "image/png", Text: text}, nil
}

func decodeLoginQRPayload(payload []byte) (QRCode, error) {
	var envelope struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := decodeJSON(payload, &envelope); err != nil {
		return QRCode{}, fmt.Errorf("decode login response: %w", err)
	}
	if envelope.Code != 0 {
		return QRCode{}, coreError(envelope.Code, envelope.Message)
	}
	var data any
	if len(envelope.Data) > 0 {
		if err := decodeJSON(envelope.Data, &data); err != nil {
			return QRCode{}, fmt.Errorf("decode login data: %w", err)
		}
	}
	if object, ok := data.(map[string]any); ok {
		if inner, exists := object["data"]; exists {
			if text, ok := inner.(string); ok && strings.TrimSpace(text) != "" {
				if image, mimeType, ok := decodeImageString(strings.TrimSpace(text)); ok {
					return QRCode{Image: image, MIME: mimeType, Text: "login"}, nil
				}
				if decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text)); err == nil {
					mimeType := http.DetectContentType(decoded)
					if strings.HasPrefix(mimeType, "image/") {
						return QRCode{Image: decoded, MIME: mimeType, Text: "login"}, nil
					}
				}
				return renderQRText(strings.TrimSpace(text))
			}
		}
		for _, key := range []string{"url", "uuid", "qrcode", "qr_code", "content"} {
			if text := anyString(object[key]); text != "" {
				return renderQRText(text)
			}
		}
	}
	if text, ok := data.(string); ok && strings.TrimSpace(text) != "" {
		if image, mimeType, ok := decodeImageString(strings.TrimSpace(text)); ok {
			return QRCode{Image: image, MIME: mimeType, Text: "login"}, nil
		}
		return renderQRText(strings.TrimSpace(text))
	}
	return decodeQRCode(payload)
}

func decodeJSON(payload []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	return decoder.Decode(target)
}

func renderQRText(text string) (QRCode, error) {
	text = unwrapQRServiceURL(text)
	if image, mimeType, ok := decodeImageString(text); ok {
		return QRCode{Image: image, MIME: mimeType, Text: "login"}, nil
	}
	image, err := qrcode.Encode(text, qrcode.Medium, 320)
	if err != nil {
		return QRCode{}, fmt.Errorf("render login QR: %w", err)
	}
	return QRCode{Image: image, MIME: "image/png", Text: text}, nil
}

// unwrapQRServiceURL removes QR-image-service wrappers such as
// https://api.qrtool.cn/?text=<login-url>. Golem Core emits the wrapper when
// its qrcode_api option is configured. Encoding the wrapper makes the scanner
// open the QR image itself instead of the WeChat login page.
func unwrapQRServiceURL(text string) string {
	for depth := 0; depth < 3; depth++ {
		parsed, err := url.Parse(strings.TrimSpace(text))
		if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
			return text
		}
		inner := strings.TrimSpace(parsed.Query().Get("text"))
		if inner == "" {
			return text
		}
		innerURL, err := url.Parse(inner)
		if err != nil || innerURL.Host == "" || (innerURL.Scheme != "http" && innerURL.Scheme != "https") {
			return text
		}
		if strings.EqualFold(innerURL.Host, parsed.Host) {
			return text
		}
		text = inner
	}
	return text
}

func extractQRText(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		for _, key := range []string{"qrcode", "qr_code", "qrCode", "url", "content", "data", "uuid", "key"} {
			if text := anyString(typed[key]); text != "" {
				return text
			}
		}
	}
	return ""
}

func decodeImageString(value string) ([]byte, string, bool) {
	candidates := []string{value}
	if comma := strings.IndexByte(value, ','); comma > 0 {
		candidates = append(candidates, value[comma+1:])
	}
	for _, candidate := range candidates {
		candidate = strings.TrimSpace(candidate)
		if len(candidate) < 64 {
			continue
		}
		for _, encoding := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
			decoded, err := encoding.DecodeString(candidate)
			if err != nil || len(decoded) < 8 {
				continue
			}
			mimeType := http.DetectContentType(decoded)
			if strings.HasPrefix(mimeType, "image/") {
				return decoded, mimeType, true
			}
		}
	}
	return nil, "", false
}

func compact(value []byte) string {
	var buffer bytes.Buffer
	if json.Compact(&buffer, value) == nil {
		return buffer.String()
	}
	return strings.TrimSpace(string(value))
}
