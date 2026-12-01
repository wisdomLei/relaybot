package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"relaybot/channel"
)

// FrameType is the discriminator inside a frame envelope.
type FrameType string

const (
	FrameSend     FrameType = "send"
	FrameRecall   FrameType = "recall"
	FrameManage   FrameType = "manage"
	FrameConfig   FrameType = "config"
	FrameInvoke   FrameType = "invoke"
	FrameShutdown FrameType = "shutdown"
	FrameResult   FrameType = "result"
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

// ConfigCommand pushes the current settings to the extension.
type ConfigCommand struct {
	Settings json.RawMessage `json:"settings"`
}

// InvokeCommand asks a plugin to handle one invocation. Method selects the
// payload shape; plugin-specific payloads are defined by the plugin ABI that
// replaces the current SDK.
type InvokeCommand struct {
	Method  string          `json:"method"`
	Payload json.RawMessage `json:"payload,omitempty"`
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
}

// Code is a stable machine-readable error category.
type Code string

const (
	CodeUnsupported    Code = "unsupported"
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

// FromError builds a wire error from any error.
func FromError(err error) *Error {
	if err == nil {
		return nil
	}
	return &Error{Code: CodeForError(err), Message: err.Error()}
}

// AsError converts a wire error back into a host sentinel error so callers can
// keep using errors.Is.
func (e *Error) AsError() error {
	if e == nil {
		return nil
	}
	sentinel := map[Code]error{
		CodeUnsupported:    channel.ErrUnsupported,
		CodePermission:     channel.ErrPermission,
		CodeNotFound:       channel.ErrNotFound,
		CodeExpired:        channel.ErrExpired,
		CodeRateLimited:    channel.ErrRateLimited,
		CodeUnavailable:    channel.ErrUnavailable,
		CodeOutcomeUnknown: channel.ErrOutcomeUnknown,
	}[e.Code]
	if sentinel == nil {
		return errors.New(string(e.Code) + ": " + e.Message)
	}
	if e.Message == "" {
		return sentinel
	}
	return fmt.Errorf("%w: %s", sentinel, e.Message)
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

// NewConfigFrame builds a settings push frame.
func NewConfigFrame(commandID string, settings json.RawMessage) (Frame, error) {
	return newCommandFrame(FrameConfig, commandID, ConfigCommand{Settings: settings})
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
	return f.Type == FrameResult && f.OK != nil && *f.OK
}

// ResultError returns the wire error of a failed result frame, or nil.
func (f Frame) ResultError() error {
	if f.Type != FrameResult || (f.OK != nil && *f.OK) {
		return nil
	}
	if f.Error != nil {
		return f.Error.AsError()
	}
	return errors.New("protocol: result failed without an error")
}
