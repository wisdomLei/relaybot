// Package protocol defines the versioned JSON wire format shared by the dev
// bridge server and the development-host client. SDK types are converted to
// explicit DTOs because several SDK structs are not JSON-round-trippable.
package protocol

import (
	"encoding/json"
	"time"
)

// Version is the only wire protocol version accepted by this build.
const Version = 1

// Frame is one server-sent SSE frame.
type Frame struct {
	V          int                   `json:"v"`
	Type       string                `json:"type"`
	RequestID  string                `json:"request_id,omitempty"`
	Kind       string                `json:"kind,omitempty"`
	Capability *CapabilityRequestDTO `json:"capability,omitempty"`
	Command    *CommandInvocationDTO `json:"command,omitempty"`
	TimeoutMS  int64                 `json:"timeout_ms,omitempty"`
	TS         time.Time             `json:"ts,omitempty"`
	Reason     string                `json:"reason,omitempty"`
	Error      *ErrorDTO             `json:"error,omitempty"`
}

// RegisterRequest is sent by the development host after the plugin process is
// ready.
type RegisterRequest struct {
	V           int             `json:"v"`
	PluginID    string          `json:"plugin_id"`
	Name        string          `json:"name,omitempty"`
	Version     string          `json:"version,omitempty"`
	HostLabel   string          `json:"host_label,omitempty"`
	PID         int             `json:"pid,omitempty"`
	Concurrency int             `json:"concurrency,omitempty"`
	Descriptor  json.RawMessage `json:"descriptor"`
	Keywords    []KeywordDTO    `json:"keywords,omitempty"`
}

// KeywordDTO mirrors a manifest keyword and its aliases.
type KeywordDTO struct {
	Keyword string   `json:"keyword"`
	Aliases []string `json:"aliases,omitempty"`
}

// RegisterResponse is returned by POST /v1/register.
type RegisterResponse struct {
	SessionID            string    `json:"session_id"`
	PluginID             string    `json:"plugin_id"`
	HeartbeatSeconds     int       `json:"heartbeat_seconds"`
	MaxInlineBytes       int       `json:"max_inline_bytes"`
	AcceptedCapabilities []string  `json:"accepted_capabilities"`
	IgnoredCapabilities  []string  `json:"ignored_capabilities"`
	ServerTime           time.Time `json:"server_time"`
}

// ContactDTO mirrors contact.Contact.
type ContactDTO struct {
	Username string `json:"username"`
	Kind     uint8  `json:"kind"`
	Nickname string `json:"nickname,omitempty"`
	Remark   string `json:"remark,omitempty"`
}

// MemberDTO mirrors chatroom.Member.
type MemberDTO struct {
	Username    string `json:"username"`
	Chatroom    string `json:"chatroom"`
	DisplayName string `json:"display_name,omitempty"`
	Nickname    string `json:"nickname,omitempty"`
}

// TextDataDTO is the only message data variant accepted in protocol v1.
type TextDataDTO struct {
	Kind string `json:"kind"`
}

// MessageDTO mirrors message.Message without its closed Data interface.
type MessageDTO struct {
	ID        uint64       `json:"id"`
	Type      uint8        `json:"type"`
	Sender    ContactDTO   `json:"sender"`
	Receiver  ContactDTO   `json:"receiver"`
	Member    *MemberDTO   `json:"member,omitempty"`
	Content   string       `json:"content"`
	Raw       []byte       `json:"raw,omitempty"`
	Timestamp time.Time    `json:"timestamp"`
	Data      *TextDataDTO `json:"data,omitempty"`
}

// CommandInvocationDTO mirrors command.Invocation.
type CommandInvocationDTO struct {
	Tokens  []string    `json:"tokens"`
	Raw     string      `json:"raw"`
	Message *MessageDTO `json:"message,omitempty"`
	Owner   bool        `json:"owner"`
}

// CapabilityRequestDTO mirrors capability.Request.
type CapabilityRequestDTO struct {
	Name        string `json:"name"`
	ContentType string `json:"content_type"`
	Payload     []byte `json:"payload"`
}

// CapabilityResultDTO mirrors capability.Result.
type CapabilityResultDTO struct {
	ContentType string `json:"content_type"`
	Payload     []byte `json:"payload"`
}

// ResultRequest is posted by the development host for an invoke.
type ResultRequest struct {
	V         int                  `json:"v"`
	RequestID string               `json:"request_id"`
	Kind      string               `json:"kind"`
	OK        bool                 `json:"ok"`
	Result    *CapabilityResultDTO `json:"result,omitempty"`
	Error     *ErrorDTO            `json:"error,omitempty"`
}

// ErrorDTO is the stable, redacted representation of an SDK error.
type ErrorDTO struct {
	Category     int    `json:"category"`
	Operation    string `json:"operation,omitempty"`
	Outcome      int    `json:"outcome,omitempty"`
	Reason       string `json:"reason,omitempty"`
	RetryAfterMS int64  `json:"retry_after_ms,omitempty"`
}

// SendResultDTO mirrors message.SendResult.
type SendResultDTO struct {
	ID         uint64     `json:"id"`
	NewID      uint64     `json:"new_id"`
	ClientID   string     `json:"client_id,omitempty"`
	Sender     ContactDTO `json:"sender"`
	Receiver   ContactDTO `json:"receiver"`
	Type       uint8      `json:"type"`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
	ServerTime *time.Time `json:"server_time,omitempty"`
	Outcome    int        `json:"outcome"`
}

// Host invoke method names. The wire protocol carries a method name and opaque
// params instead of one endpoint per capability, so the development host
// follows the host's capability surface without a second implementation.
const (
	MethodSendText   = "messages.send_text"
	MethodSendMedia  = "messages.send_media"
	MethodDownload   = "messages.download"
	MethodAIActivity = "relaybot.ai.activity.v1"
)

// HostInvokeRequest calls one host capability for an attached session.
type HostInvokeRequest struct {
	V      int             `json:"v"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// HostInvokeResponse carries a method-specific result or an SDK error.
type HostInvokeResponse struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *ErrorDTO       `json:"error,omitempty"`
}

// SendTextParams is the params payload for MethodSendText.
type SendTextParams struct {
	Target   string   `json:"target"`
	Text     string   `json:"text"`
	Mentions []string `json:"mentions,omitempty"`
}

// AIActivityParams carries the already-redacted provider exchange. Exactly one
// of Trace and Chunk is set; the bridge treats both as data and applies the same
// validation as a local plugin process.
type AIActivityParams struct {
	TraceID string          `json:"trace_id"`
	Trace   json.RawMessage `json:"trace,omitempty"`
	Chunk   json.RawMessage `json:"chunk,omitempty"`
}

// SendMediaParams is the params payload for MethodSendMedia. Data is
// base64-encoded on the wire by encoding/json.
type SendMediaParams struct {
	Target string `json:"target"`
	Name   string `json:"name,omitempty"`
	Type   uint8  `json:"type"`
	Data   []byte `json:"data"`
}

// DownloadParams is the params payload for MethodDownload with the original
// message. The host owns the Core connection, which is required for WeChat 4.x
// images that carry a CDN file id and AES key instead of a URL.
type DownloadParams struct {
	Message *MessageDTO `json:"message"`
}

// DownloadResult carries the downloaded image bytes. Data is base64-encoded on
// the wire by encoding/json.
type DownloadResult struct {
	Data        []byte `json:"data"`
	ContentType string `json:"content_type,omitempty"`
}

// ErrorResponse is the HTTP-level error envelope used by the bridge server.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody is the machine-readable part of an HTTP error.
type ErrorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable,omitempty"`
}
