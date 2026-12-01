// Package abi converts between the platform-owned plugin model and the legacy
// go-plugin SDK. Only adapter code imports it.
package abi

import (
	"errors"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/chatroom"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/contact"
	sdkmessage "github.com/golemwx/sdk/message"
	sdkplugin "github.com/golemwx/sdk/plugin"

	"relaybot/internal/pluginabi"
)

// DescriptorFromSDK converts a plugin-reported descriptor.
func DescriptorFromSDK(value sdkplugin.Descriptor) pluginabi.Descriptor {
	descriptor := pluginabi.Descriptor{
		Metadata: pluginabi.Metadata{
			ID: value.Metadata.ID, Name: value.Metadata.Name, Description: value.Metadata.Description,
			Author: value.Metadata.Author, Version: value.Metadata.Version,
		},
		Commands:      SchemaFromSDK(value.Commands),
		HasConfig:     value.HasConfig,
		DefaultConfig: append([]byte(nil), value.DefaultConfig...),
	}
	for _, subscription := range value.Subscriptions {
		descriptor.Subscriptions = append(descriptor.Subscriptions, pluginabi.Subscription{
			Topic:    pluginabi.SubscriptionTopic(subscription.Topic),
			Mode:     pluginabi.SubscriptionMode(subscription.Mode),
			Priority: subscription.Priority,
		})
	}
	for _, specification := range value.Capabilities {
		descriptor.Capabilities = append(descriptor.Capabilities, CapabilitySpecFromSDK(specification))
	}
	return descriptor
}

// SchemaFromSDK converts a command tree.
func SchemaFromSDK(value command.Schema) pluginabi.Schema {
	schema := pluginabi.Schema{Roots: make([]pluginabi.Node, 0, len(value.Roots))}
	for _, node := range value.Roots {
		schema.Roots = append(schema.Roots, NodeFromSDK(node))
	}
	return schema
}

// NodeFromSDK converts one command node.
func NodeFromSDK(value command.Node) pluginabi.Node {
	node := pluginabi.Node{
		Name: value.Name, Aliases: append([]string(nil), value.Aliases...), Help: value.Help,
		Scope: pluginabi.Scope(value.Scope),
	}
	for _, argument := range value.Arguments {
		node.Arguments = append(node.Arguments, pluginabi.Argument{
			Name: argument.Name, Short: argument.Short, Positional: argument.Positional,
			Type: pluginabi.ValueType(argument.Type), Required: argument.Required,
			Repeated: argument.Repeated, Default: argument.Default,
			Enum: append([]string(nil), argument.Enum...), Help: argument.Help,
		})
	}
	for _, child := range value.Children {
		node.Children = append(node.Children, NodeFromSDK(child))
	}
	return node
}

// CapabilitySpecFromSDK converts capability metadata.
func CapabilitySpecFromSDK(value capability.Spec) pluginabi.CapabilitySpec {
	return pluginabi.CapabilitySpec{
		Name: value.Name, Description: value.Description,
		InputType: value.InputType, OutputType: value.OutputType,
		MaxInlineSize: value.MaxInlineSize,
	}
}

// CapabilityRequestToSDK converts an inbound capability request.
func CapabilityRequestToSDK(value pluginabi.CapabilityRequest) capability.Request {
	return capability.Request{Name: value.Name, ContentType: value.ContentType, Payload: value.Payload}
}

// CapabilityResultFromSDK converts a plugin result.
func CapabilityResultFromSDK(value capability.Result) pluginabi.CapabilityResult {
	return pluginabi.CapabilityResult{ContentType: value.ContentType, Payload: value.Payload}
}

// InvocationToSDK converts a command invocation and its message.
func InvocationToSDK(value pluginabi.Invocation) command.Invocation {
	invocation := command.Invocation{
		Tokens: append([]string(nil), value.Tokens...), Raw: value.Raw, Owner: value.Owner,
	}
	if value.Message == nil {
		return invocation
	}
	message := &sdkmessage.Message{
		ID:        value.Message.ID,
		Type:      sdkmessage.Type(value.Message.Type),
		Content:   value.Message.Content,
		Raw:       append([]byte(nil), value.Message.Raw...),
		Timestamp: value.Message.Timestamp,
		Sender: contact.Contact{
			Username: value.Message.Sender.Username, Nickname: value.Message.Sender.Nickname,
			Remark: value.Message.Sender.Remark, Kind: contact.Kind(value.Message.Sender.Kind),
		},
		Receiver: contact.Contact{
			Username: value.Message.Receiver.Username, Nickname: value.Message.Receiver.Nickname,
			Remark: value.Message.Receiver.Remark, Kind: contact.Kind(value.Message.Receiver.Kind),
		},
	}
	if value.Message.Type == pluginabi.MessageText {
		message.Data = &sdkmessage.Text{}
	}
	if member := value.Message.Member; member != nil {
		message.Member = &chatroom.Member{
			Username: member.Username, Chatroom: member.Chatroom,
			DisplayName: member.DisplayName, Nickname: member.Nickname,
		}
	}
	invocation.Message = message
	return invocation
}

// FromSDKError converts an SDK business error to the platform error type.
func FromSDKError(err error) error {
	if err == nil {
		return nil
	}
	var business *sdk.Error
	if errors.As(err, &business) && business != nil {
		return &pluginabi.Error{
			Category:   pluginabi.Category(business.Category),
			Operation:  business.Operation,
			Outcome:    pluginabi.WriteOutcome(business.Outcome),
			Reason:     business.Reason,
			RetryAfter: business.RetryAfter,
		}
	}
	return err
}

// ToSDKError converts a platform business error to the SDK error type.
func ToSDKError(err error) error {
	if err == nil {
		return nil
	}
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
