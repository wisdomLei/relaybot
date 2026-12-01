package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/chatroom"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/contact"
	sdkmessage "github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"

	"relaybot/internal/domain"
)

const (
	maxCommandTokens = 256
	maxCommandRaw    = 64 << 10
	maxReason        = 300
)

// ValidPluginID applies the same identifier rules as the SDK runtime.
func ValidPluginID(id string) bool {
	return domain.ValidPluginID(id)
}

// MessageToDTO converts an SDK message to its wire representation.
func MessageToDTO(value *sdkmessage.Message) *MessageDTO {
	if value == nil {
		return nil
	}
	result := &MessageDTO{
		ID:        value.ID,
		Type:      uint8(value.Type),
		Sender:    contactToDTO(value.Sender),
		Receiver:  contactToDTO(value.Receiver),
		Content:   value.Content,
		Raw:       append([]byte(nil), value.Raw...),
		Timestamp: value.Timestamp,
	}
	if value.Member != nil {
		result.Member = &MemberDTO{
			Username:    value.Member.Username,
			Chatroom:    value.Member.Chatroom,
			DisplayName: value.Member.DisplayName,
			Nickname:    value.Member.Nickname,
		}
	}
	switch value.Data.(type) {
	case nil:
	case *sdkmessage.Text:
		result.Data = &TextDataDTO{Kind: "text"}
	default:
		// v1 has no representation for media data. Content and Raw are still
		// preserved; a text-only plugin can continue to work with them.
	}
	return result
}

// ToSDK converts a wire message back to an SDK message.
func (d *MessageDTO) ToSDK() (*sdkmessage.Message, error) {
	if d == nil {
		return nil, nil
	}
	value := &sdkmessage.Message{
		ID:        d.ID,
		Type:      sdkmessage.Type(d.Type),
		Sender:    contactFromDTO(d.Sender),
		Receiver:  contactFromDTO(d.Receiver),
		Content:   d.Content,
		Raw:       append([]byte(nil), d.Raw...),
		Timestamp: d.Timestamp,
	}
	if d.Member != nil {
		value.Member = &chatroom.Member{
			Username:    d.Member.Username,
			Chatroom:    d.Member.Chatroom,
			DisplayName: d.Member.DisplayName,
			Nickname:    d.Member.Nickname,
		}
	}
	if d.Data != nil {
		if strings.ToLower(strings.TrimSpace(d.Data.Kind)) != "text" {
			return nil, fmt.Errorf("unsupported message data kind %q", d.Data.Kind)
		}
		value.Data = &sdkmessage.Text{}
	}
	return value, nil
}

func contactToDTO(value contact.Contact) ContactDTO {
	return ContactDTO{
		Username: value.Username,
		Kind:     uint8(value.Kind),
		Nickname: value.Nickname,
		Remark:   value.Remark,
	}
}

func contactFromDTO(value ContactDTO) contact.Contact {
	return contact.Contact{
		Username: value.Username,
		Kind:     contact.Kind(value.Kind),
		Nickname: value.Nickname,
		Remark:   value.Remark,
	}
}

// CommandToDTO converts a routed command invocation to the wire format.
func CommandToDTO(value command.Invocation) *CommandInvocationDTO {
	result := &CommandInvocationDTO{
		Tokens: append([]string(nil), value.Tokens...),
		Raw:    value.Raw,
		Owner:  value.Owner,
	}
	result.Message = MessageToDTO(value.Message)
	return result
}

// ToSDK converts a wire command invocation back to an SDK invocation.
func (d *CommandInvocationDTO) ToSDK() (command.Invocation, error) {
	var result command.Invocation
	if d == nil {
		return result, errors.New("command invocation is empty")
	}
	if len(d.Tokens) > maxCommandTokens {
		return result, fmt.Errorf("command has too many tokens: %d", len(d.Tokens))
	}
	if len(d.Raw) > maxCommandRaw {
		return result, fmt.Errorf("command raw text is too large: %d bytes", len(d.Raw))
	}
	message, err := d.Message.ToSDK()
	if err != nil {
		return result, err
	}
	result.Tokens = append([]string(nil), d.Tokens...)
	result.Raw = d.Raw
	result.Message = message
	result.Owner = d.Owner
	return result, nil
}

// CapabilityRequestToDTO converts a capability request to the wire format.
func CapabilityRequestToDTO(value capability.Request) *CapabilityRequestDTO {
	return &CapabilityRequestDTO{
		Name:        value.Name,
		ContentType: value.ContentType,
		Payload:     append([]byte(nil), value.Payload...),
	}
}

// ToSDK converts a wire capability request back to an SDK request.
func (d *CapabilityRequestDTO) ToSDK() (capability.Request, error) {
	var result capability.Request
	if d == nil {
		return result, errors.New("capability request is empty")
	}
	if strings.TrimSpace(d.Name) == "" {
		return result, errors.New("capability name is empty")
	}
	if len(d.Payload) > capability.MaxInlineSize {
		return result, fmt.Errorf("capability payload exceeds %d bytes", capability.MaxInlineSize)
	}
	return capability.Request{
		Name:        d.Name,
		ContentType: d.ContentType,
		Payload:     append([]byte(nil), d.Payload...),
	}, nil
}

// CapabilityResultToDTO converts a capability result to the wire format.
func CapabilityResultToDTO(value capability.Result) *CapabilityResultDTO {
	return &CapabilityResultDTO{
		ContentType: value.ContentType,
		Payload:     append([]byte(nil), value.Payload...),
	}
}

// ToSDK converts a wire capability result back to an SDK result.
func (d *CapabilityResultDTO) ToSDK() (capability.Result, error) {
	var result capability.Result
	if d == nil {
		return result, errors.New("capability result is empty")
	}
	if len(d.Payload) > capability.MaxInlineSize {
		return result, fmt.Errorf("capability result exceeds %d bytes", capability.MaxInlineSize)
	}
	return capability.Result{
		ContentType: d.ContentType,
		Payload:     append([]byte(nil), d.Payload...),
	}, nil
}

// ErrorFromSDK maps an SDK or opaque error to the wire format.
func ErrorFromSDK(err error) *ErrorDTO {
	if err == nil {
		return nil
	}
	var apiErr *sdk.Error
	if errors.As(err, &apiErr) {
		return &ErrorDTO{
			Category:     int(apiErr.Category),
			Operation:    apiErr.Operation,
			Outcome:      int(apiErr.Outcome),
			Reason:       truncate(apiErr.Reason, maxReason),
			RetryAfterMS: apiErr.RetryAfter.Milliseconds(),
		}
	}
	return &ErrorDTO{
		Category:  int(sdk.CategoryInternal),
		Operation: "devbridge",
		Outcome:   int(sdk.OutcomeUnspecified),
		Reason:    truncate(err.Error(), maxReason),
	}
}

// ToSDK converts a wire error back to an SDK error.
func (d *ErrorDTO) ToSDK() *sdk.Error {
	if d == nil {
		return nil
	}
	return &sdk.Error{
		Category:   sdk.Category(d.Category),
		Operation:  d.Operation,
		Outcome:    sdk.WriteOutcome(d.Outcome),
		Reason:     d.Reason,
		RetryAfter: time.Duration(d.RetryAfterMS) * time.Millisecond,
	}
}

// SendResultToDTO converts a host send result to the wire format.
func SendResultToDTO(value *sdkmessage.SendResult) *SendResultDTO {
	if value == nil {
		return nil
	}
	return &SendResultDTO{
		ID:         value.ID,
		NewID:      value.NewID,
		ClientID:   value.ClientID,
		Sender:     contactToDTO(value.Sender),
		Receiver:   contactToDTO(value.Receiver),
		Type:       uint8(value.Type),
		CreatedAt:  cloneTime(value.CreatedAt),
		ServerTime: cloneTime(value.ServerTime),
		Outcome:    int(value.Outcome),
	}
}

// SendResultFromDTO converts a wire send result back to the SDK type.
func SendResultFromDTO(value *SendResultDTO) *sdkmessage.SendResult {
	if value == nil {
		return nil
	}
	return &sdkmessage.SendResult{
		ID:         value.ID,
		NewID:      value.NewID,
		ClientID:   value.ClientID,
		Sender:     contactFromDTO(value.Sender),
		Receiver:   contactFromDTO(value.Receiver),
		Type:       sdkmessage.Type(value.Type),
		CreatedAt:  cloneTime(value.CreatedAt),
		ServerTime: cloneTime(value.ServerTime),
		Outcome:    sdk.WriteOutcome(value.Outcome),
	}
}

// DescriptorFromJSON decodes the descriptor submitted during registration.
func DescriptorFromJSON(raw json.RawMessage) (plugin.Descriptor, error) {
	var descriptor plugin.Descriptor
	if len(bytes.TrimSpace(raw)) == 0 {
		return descriptor, errors.New("descriptor is empty")
	}
	if err := json.Unmarshal(raw, &descriptor); err != nil {
		return descriptor, fmt.Errorf("decode descriptor: %w", err)
	}
	if !ValidPluginID(descriptor.Metadata.ID) {
		return descriptor, fmt.Errorf("descriptor metadata.id %q is invalid", descriptor.Metadata.ID)
	}
	return descriptor, nil
}

func cloneTime(value *time.Time) *time.Time {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}
