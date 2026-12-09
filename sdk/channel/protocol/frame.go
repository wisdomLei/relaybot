package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// FrameType is the discriminator inside a frame envelope.
type FrameType string

const (
	FrameSend       FrameType = "send"
	FrameRecall     FrameType = "recall"
	FrameManage     FrameType = "manage"
	FrameConfig     FrameType = "config"
	FrameInvoke     FrameType = "invoke"
	FrameToolCall   FrameType = "tool.call"
	FrameToolResult FrameType = "tool.result"
	FrameShutdown   FrameType = "shutdown"
	FrameResult     FrameType = "result"

	// Login frames. The host renders the unified login entry and forwards
	// input; the adapter owns the login session and answers with login.qr or
	// login.status as the result of the command it received.
	FrameLoginStart  FrameType = "login.start"
	FrameLoginSubmit FrameType = "login.submit"
	FrameLoginCancel FrameType = "login.cancel"
	FrameLoginQR     FrameType = "login.qr"
	FrameLoginStatus FrameType = "login.status"
)

// Login methods an adapter may declare in channels[].login.methods.
const (
	LoginMethodQR       = "qr"
	LoginMethodPassword = "password"
)

// Login states reported by an adapter in a login.status result.
const (
	LoginWaiting = "waiting"
	LoginScanned = "scanned"
	LoginSuccess = "success"
	LoginFailed  = "failed"
)

// Frame is the envelope exchanged over the command stream (host to extension)
// and the result endpoint (extension to host).
type Frame struct {
	Version int             `json:"v"`
	Type    FrameType       `json:"type"`
	ID      string          `json:"id,omitempty"`
	TS      time.Time       `json:"ts,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
	OK      *bool           `json:"ok,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// SendCommand is the payload of a send frame.
type SendCommand struct {
	ChannelID string   `json:"channelId"`
	Outbound  Outbound `json:"outbound"`
}

// ManageCommand is the payload of a group management frame.
type ManageCommand struct {
	ChannelID string        `json:"channelId"`
	Request   ManageRequest `json:"request"`
}

// LoginStartCommand asks an adapter to begin a QR login for one channel.
type LoginStartCommand struct {
	ChannelID string `json:"channelId"`
	// Refresh is true when the host only wants the current state of a flow
	// that is already running. An adapter must keep the QR code it already
	// issued and answer with login.status instead of starting over.
	Refresh bool `json:"refresh,omitempty"`
}

// LoginSubmitCommand forwards account credentials to the adapter. The host
// keeps them in memory for the duration of the call only: it never stores,
// logs or audits the password.
type LoginSubmitCommand struct {
	ChannelID string `json:"channelId"`
	Username  string `json:"username"`
	Password  string `json:"password"`
}

// String redacts the password so an accidental %v or %s in a log line cannot
// leak the credential. The JSON encoding is unaffected.
func (c LoginSubmitCommand) String() string {
	return fmt.Sprintf("{channelId:%s username:%s password:[redacted]}", c.ChannelID, c.Username)
}

// LoginCancelCommand asks the adapter to abandon the running login flow.
type LoginCancelCommand struct {
	ChannelID string `json:"channelId"`
}

// LoginQR is the adapter's answer to login.start when it has a QR code to
// display. DataURL is an image data URL the panel renders directly; it is never
// written to disk by the host.
type LoginQR struct {
	ChannelID string    `json:"channelId"`
	DataURL   string    `json:"dataUrl"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
	// Status is optional and defaults to waiting.
	Status string `json:"status,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// LoginStatus is the adapter's answer when there is no QR code to show, or
// when a submitted credential or a cancel changed the flow state.
type LoginStatus struct {
	ChannelID string `json:"channelId"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
}

// LoginAnswer is the decoded form of a login.qr or login.status result frame.
// Exactly one field is set.
type LoginAnswer struct {
	QR     *LoginQR
	Status *LoginStatus
}

// ConfigCommand pushes the current settings to the extension.
type ConfigCommand struct {
	Settings json.RawMessage `json:"settings"`
}

// InvocationKind tells a plugin which dispatch path delivered the invocation.
type InvocationKind string

const (
	InvokeTrigger  InvocationKind = "trigger"
	InvokeObserver InvocationKind = "observer"
	// InvokeRecall is a notification-only delivery for a plugin that subscribed
	// to message.recalled. There is no trigger and no reply.
	InvokeRecall InvocationKind = "recall"
)

// Invocation is the dispatch view a plugin receives. It already has the wake
// mention stripped, identities are channel-scoped, and media inside Segments is
// a blob placeholder. Quote is complete: plugins must not be given a trimmed
// quote.
type Invocation struct {
	Kind         InvocationKind `json:"kind"`
	ChannelID    string         `json:"channelId"`
	Conversation Conversation   `json:"conversation"`
	Message      MessageRef     `json:"message"`
	// MessageID is the host row id, usable with history.get and media.read.
	MessageID       int64     `json:"messageId,omitempty"`
	Sender          Actor     `json:"sender"`
	Body            string    `json:"body"`
	Segments        []Segment `json:"segments,omitempty"`
	Mentions        []Actor   `json:"mentions,omitempty"`
	Quote           *Quote    `json:"quote,omitempty"`
	Trigger         string    `json:"trigger,omitempty"`
	Args            string    `json:"args,omitempty"`
	TriggeredPlugin string    `json:"triggeredPlugin,omitempty"`
	WakeReason      string    `json:"wakeReason,omitempty"`
	ReceivedAt      time.Time `json:"receivedAt"`
	// Recall is set for InvokeRecall. Message and MessageID identify the
	// withdrawn message; Body and Segments are deliberately empty.
	Recall *RecallNotice `json:"recall,omitempty"`
}

// InvocationResult is a plugin's optional direct reply. The host still validates
// it against the channel capability matrix before sending. Target may be empty,
// in which case the host replies to the invocation conversation.
type InvocationResult struct {
	Reply *Outbound       `json:"reply,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
}

// ToolCallCommand asks a plugin to run one of its declared tools.
type ToolCallCommand struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// ToolResult is a plugin tool outcome. Content uses the unified segment shape;
// Structured is arbitrary JSON the host does not interpret.
type ToolResult struct {
	Content    []Segment       `json:"content,omitempty"`
	Structured json.RawMessage `json:"structured,omitempty"`
}

// PagesUpdate is the body of POST /v1/pages. Pages is the complete set the
// plugin now offers; an empty list removes every page. The host validates the
// whole batch and either replaces the table or rejects it unchanged.
type PagesUpdate struct {
	Pages []PageDescriptor `json:"pages"`
}

// PagesUpdateResponse is the 200 answer to POST /v1/pages. Pages is the list
// the host actually accepted.
type PagesUpdateResponse struct {
	Pages []PageDescriptor `json:"pages"`
}

// PagesUpdateError is the 400 answer to POST /v1/pages. The whole batch is
// rejected when any entry appears in Rejected.
type PagesUpdateError struct {
	Error    string          `json:"error"`
	Rejected []PageRejection `json:"rejected"`
}

// PagesUpdateErrorCode is the stable Error value of PagesUpdateError.
const PagesUpdateErrorCode = "invalid_pages"

// Call is a plugin request for one host service.
type Call struct {
	Capability string          `json:"capability"`
	Payload    json.RawMessage `json:"payload,omitempty"`
}

// CallResponse is the synchronous answer to a host service call.
type CallResponse struct {
	OK      bool            `json:"ok"`
	Payload json.RawMessage `json:"payload,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// ShutdownCommand asks the extension to stop. The host still supervises the
// process and will terminate it if it does not exit in time.
type ShutdownCommand struct {
	Reason string `json:"reason,omitempty"`
}

// ResultPayload carries the outcome of a command.
type ResultPayload struct {
	Receipt *Receipt        `json:"receipt,omitempty"`
	Manage  *ManageResult   `json:"manage,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
	// QR and Status are a login command's answer. They use the documented
	// login.qr / login.status shapes; the host decodes them by frame type.
	QR     *LoginQR     `json:"qr,omitempty"`
	Status *LoginStatus `json:"status,omitempty"`
	// Reply is a plugin's optional direct reply to an invoke frame.
	Reply *Outbound `json:"reply,omitempty"`
	// Content and Structured are a plugin tool result. They use the documented
	// top-level tool.result shape so the host decodes the same struct.
	Content    []Segment       `json:"content,omitempty"`
	Structured json.RawMessage `json:"structured,omitempty"`
}

// Code is a stable machine-readable error category.
type Code string

const (
	CodeUnsupported    Code = "unsupported"
	CodeInvalid        Code = "invalid"
	CodePermission     Code = "permission"
	CodeNotFound       Code = "not_found"
	CodeExpired        Code = "expired"
	CodeRateLimited    Code = "rate_limited"
	CodeUnavailable    Code = "unavailable"
	CodeOutcomeUnknown Code = "outcome_unknown"
	CodeInternal       Code = "internal"
)

// Error is the wire form of an extension failure.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message,omitempty"`
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Message
}

// CodeForError maps a host sentinel error to the wire category. Unknown errors
// become CodeInternal; callers should wrap sentinel errors with %w so the
// category survives.
func CodeForError(err error) Code {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, channel.ErrUnsupported):
		return CodeUnsupported
	case errors.Is(err, channel.ErrInvalid):
		return CodeInvalid
	case errors.Is(err, channel.ErrPermission):
		return CodePermission
	case errors.Is(err, channel.ErrNotFound):
		return CodeNotFound
	case errors.Is(err, channel.ErrExpired):
		return CodeExpired
	case errors.Is(err, channel.ErrRateLimited):
		return CodeRateLimited
	case errors.Is(err, channel.ErrUnavailable):
		return CodeUnavailable
	case errors.Is(err, channel.ErrOutcomeUnknown):
		return CodeOutcomeUnknown
	default:
		return CodeInternal
	}
}

// FromError builds a wire error from any error. The message never repeats the
// sentinel text: the category already travels in Code, so a receiver that
// re-attaches the sentinel gets one "channel …" prefix instead of two.
func FromError(err error) *Error {
	if err == nil {
		return nil
	}
	code := CodeForError(err)
	return &Error{Code: code, Message: trimSentinelPrefix(err.Error(), code)}
}

// sentinelForCode returns the host sentinel a wire code maps back to.
func sentinelForCode(code Code) error {
	return map[Code]error{
		CodeUnsupported:    channel.ErrUnsupported,
		CodeInvalid:        channel.ErrInvalid,
		CodePermission:     channel.ErrPermission,
		CodeNotFound:       channel.ErrNotFound,
		CodeExpired:        channel.ErrExpired,
		CodeRateLimited:    channel.ErrRateLimited,
		CodeUnavailable:    channel.ErrUnavailable,
		CodeOutcomeUnknown: channel.ErrOutcomeUnknown,
	}[code]
}

// trimSentinelPrefix removes a leading "<category>: " so the wire message and
// the reconstructed error do not say the same thing twice. Messages without
// the prefix (an adapter or plugin wrote its own text) are left untouched.
func trimSentinelPrefix(message string, code Code) string {
	prefix := sentinelPrefix(code)
	if prefix == "" {
		return message
	}
	if message == prefix {
		return ""
	}
	return strings.TrimPrefix(message, prefix+": ")
}

// sentinelPrefix is the error-text prefix a code carries: the sentinel text for
// a host sentinel, and the code itself for internal, which has no sentinel but
// is still reconstructed as "internal: …".
func sentinelPrefix(code Code) string {
	if sentinel := sentinelForCode(code); sentinel != nil {
		return sentinel.Error()
	}
	if code == CodeInternal {
		return string(CodeInternal)
	}
	return ""
}

// AsError converts a wire error back into a host sentinel error so callers can
// keep using errors.Is.
func (e *Error) AsError() error {
	if e == nil {
		return nil
	}
	sentinel := sentinelForCode(e.Code)
	if sentinel == nil {
		if e.Message == "" {
			return errors.New(string(e.Code))
		}
		// Internal is reconstructed with its category prefix like a sentinel;
		// trimSentinelPrefix keeps a host error that already crossed a wire
		// from gaining a second "internal: " on every hop.
		return errors.New(string(e.Code) + ": " + trimSentinelPrefix(e.Message, e.Code))
	}
	if e.Message == "" {
		return sentinel
	}
	return fmt.Errorf("%w: %s", sentinel, trimSentinelPrefix(e.Message, e.Code))
}

func newCommandFrame(frameType FrameType, id string, payload any) (Frame, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Frame{}, fmt.Errorf("protocol: encode %s frame: %w", frameType, err)
	}
	return Frame{
		Version: FrameVersion,
		Type:    frameType,
		ID:      id,
		TS:      time.Now().UTC(),
		Payload: raw,
	}, nil
}

// NewSendFrame builds a send command frame.
func NewSendFrame(commandID, channelID string, outbound channel.Outbound) (Frame, error) {
	return newCommandFrame(FrameSend, commandID, SendCommand{
		ChannelID: channelID,
		Outbound:  OutboundToWire(outbound),
	})
}

// NewRecallFrame builds a recall command frame.
func NewRecallFrame(commandID string, request channel.RecallRequest) (Frame, error) {
	return newCommandFrame(FrameRecall, commandID, RecallToWire(request))
}

// NewManageFrame builds a group management command frame.
func NewManageFrame(commandID, channelID string, request channel.ManageRequest) (Frame, error) {
	return newCommandFrame(FrameManage, commandID, ManageCommand{
		ChannelID: channelID,
		Request:   ManageToWire(request),
	})
}

// NewInvokeFrame builds a dispatch view frame for a plugin.
func NewInvokeFrame(commandID string, invocation Invocation) (Frame, error) {
	return newCommandFrame(FrameInvoke, commandID, invocation)
}

// NewToolCallFrame builds a tool invocation frame for a plugin.
func NewToolCallFrame(commandID, name string, arguments json.RawMessage) (Frame, error) {
	return newCommandFrame(FrameToolCall, commandID, ToolCallCommand{
		Name:      name,
		Arguments: arguments,
	})
}

// NewToolResultFrame builds a successful tool result frame. Plugin processes
// return this shape through POST /results.
func NewToolResultFrame(commandID string, result ToolResult) (Frame, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return Frame{}, fmt.Errorf("protocol: encode tool result: %w", err)
	}
	ok := true
	return Frame{
		Version: FrameVersion,
		Type:    FrameToolResult,
		ID:      commandID,
		TS:      time.Now().UTC(),
		Payload: raw,
		OK:      &ok,
	}, nil
}

// NewConfigFrame builds a settings push frame.
func NewConfigFrame(commandID string, settings json.RawMessage) (Frame, error) {
	return newCommandFrame(FrameConfig, commandID, ConfigCommand{Settings: settings})
}

// NewLoginStartFrame builds a login.start command for one channel.
func NewLoginStartFrame(commandID, channelID string, refresh bool) (Frame, error) {
	return newCommandFrame(FrameLoginStart, commandID, LoginStartCommand{
		ChannelID: channelID, Refresh: refresh,
	})
}

// NewLoginSubmitFrame builds a login.submit command. The payload carries the
// password in clear text, so callers must never log the frame itself.
func NewLoginSubmitFrame(commandID, channelID, username, password string) (Frame, error) {
	return newCommandFrame(FrameLoginSubmit, commandID, LoginSubmitCommand{
		ChannelID: channelID, Username: username, Password: password,
	})
}

// NewLoginCancelFrame builds a login.cancel command for one channel.
func NewLoginCancelFrame(commandID, channelID string) (Frame, error) {
	return newCommandFrame(FrameLoginCancel, commandID, LoginCancelCommand{ChannelID: channelID})
}

// NewLoginQRResultFrame builds the login.qr result frame an adapter posts back
// for a login.start command.
func NewLoginQRResultFrame(commandID string, qr LoginQR) (Frame, error) {
	raw, err := json.Marshal(qr)
	if err != nil {
		return Frame{}, fmt.Errorf("protocol: encode login qr: %w", err)
	}
	ok := true
	return Frame{
		Version: FrameVersion,
		Type:    FrameLoginQR,
		ID:      commandID,
		TS:      time.Now().UTC(),
		Payload: raw,
		OK:      &ok,
	}, nil
}

// NewLoginStatusResultFrame builds the login.status result frame an adapter
// posts back for any login command.
func NewLoginStatusResultFrame(commandID string, status LoginStatus) (Frame, error) {
	raw, err := json.Marshal(status)
	if err != nil {
		return Frame{}, fmt.Errorf("protocol: encode login status: %w", err)
	}
	ok := true
	return Frame{
		Version: FrameVersion,
		Type:    FrameLoginStatus,
		ID:      commandID,
		TS:      time.Now().UTC(),
		Payload: raw,
		OK:      &ok,
	}, nil
}

// NewShutdownFrame builds a shutdown frame.
func NewShutdownFrame(commandID, reason string) (Frame, error) {
	return newCommandFrame(FrameShutdown, commandID, ShutdownCommand{Reason: reason})
}

// NewResultFrame builds a successful result frame.
func NewResultFrame(commandID string, payload ResultPayload) (Frame, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return Frame{}, fmt.Errorf("protocol: encode result: %w", err)
	}
	ok := true
	return Frame{
		Version: FrameVersion,
		Type:    FrameResult,
		ID:      commandID,
		TS:      time.Now().UTC(),
		Payload: raw,
		OK:      &ok,
	}, nil
}

// NewErrorResultFrame builds a failed result frame from an error.
func NewErrorResultFrame(commandID string, err error) Frame {
	ok := false
	return Frame{
		Version: FrameVersion,
		Type:    FrameResult,
		ID:      commandID,
		TS:      time.Now().UTC(),
		OK:      &ok,
		Error:   FromError(err),
	}
}

// DecodePayload unmarshals a frame payload into target.
func (f Frame) DecodePayload(target any) error {
	if len(f.Payload) == 0 {
		return errors.New("protocol: frame has no payload")
	}
	if err := json.Unmarshal(f.Payload, target); err != nil {
		return fmt.Errorf("protocol: decode %s payload: %w", f.Type, err)
	}
	return nil
}

// Succeeded reports whether a result frame indicates success.
func (f Frame) Succeeded() bool {
	return isResultFrame(f.Type) && f.OK != nil && *f.OK
}

// ResultError returns the wire error of a failed result frame, or nil.
func (f Frame) ResultError() error {
	if !isResultFrame(f.Type) || (f.OK != nil && *f.OK) {
		return nil
	}
	if f.Error != nil {
		return f.Error.AsError()
	}
	return errors.New("protocol: result failed without an error")
}

// isResultFrame accepts the generic result, a tool result and the two login
// answers, which are all the same envelope with a more specific type.
func isResultFrame(frameType FrameType) bool {
	switch frameType {
	case FrameResult, FrameToolResult, FrameLoginQR, FrameLoginStatus:
		return true
	}
	return false
}

// DecodeLoginAnswer decodes a login.qr or login.status result frame. A frame of
// any other type is rejected so an adapter cannot smuggle a login answer into
// an unrelated command.
func (f Frame) DecodeLoginAnswer() (LoginAnswer, error) {
	switch f.Type {
	case FrameLoginQR:
		var qr LoginQR
		if err := f.DecodePayload(&qr); err != nil {
			return LoginAnswer{}, err
		}
		return LoginAnswer{QR: &qr}, nil
	case FrameLoginStatus:
		var status LoginStatus
		if err := f.DecodePayload(&status); err != nil {
			return LoginAnswer{}, err
		}
		return LoginAnswer{Status: &status}, nil
	default:
		return LoginAnswer{}, fmt.Errorf("protocol: frame %q is not a login answer", f.Type)
	}
}
