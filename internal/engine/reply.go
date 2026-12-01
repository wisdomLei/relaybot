package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"relaybot/channel"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"strconv"
	"strings"
	"time"
)

func (e *Engine) reply(ctx context.Context, messageID int64, incoming Inbound, text string) error {
	return e.replyWithMentions(ctx, messageID, incoming, text, nil)
}

func (e *Engine) replyWithMentions(ctx context.Context, messageID int64, incoming Inbound, text string, mentions []string) error {
	_, err := e.sendReply(ctx, messageID, incoming, text, mentions, false)
	return err
}

// sendReply reports whether the text actually reached Core. Callers that only
// need error handling can ignore the flag; the AI path uses it to finish the
// activity turn as delivered or failed.
func (e *Engine) sendReply(ctx context.Context, messageID int64, incoming Inbound, text string, mentions []string, quote bool) (bool, error) {
	if e.hub == nil {
		_ = e.store.SetSendResult(ctx, messageID, "error: no channel")
		return false, channel.ErrUnavailable
	}
	target := targetFor(incoming)
	request := channel.TextOutbound(target, text)
	if target.ChatType == channel.ChatGroup && len(mentions) > 0 {
		request.Mentions = e.nativeMentions(incoming.ChannelID, mentions)
	}
	if quote && len(request.Mentions) == 0 {
		if quoter := e.quoteReferenceFor(incoming.ChannelID); quoter != nil {
			if reference := quoter.ReplyReference(quoteMessage(incoming)); reference != nil {
				request.ReplyTo = reference.ReplyTo
				request.RestoreData = reference.RestoreData
			}
		}
	}
	receipt, err := e.sendOutbound(ctx, incoming, request)
	if err != nil {
		result := "error: " + publicError(err)
		if errors.Is(err, channel.ErrOutcomeUnknown) {
			result = "unknown: " + publicError(err)
		}
		_ = e.store.SetSendResult(ctx, messageID, result)
		_ = e.store.AddError(ctx, "engine.send", publicError(err), target.ID)
		reason := "send_error"
		if errors.Is(err, channel.ErrUnavailable) {
			reason = "not_logged_in"
		}
		return false, e.store.MarkIgnored(ctx, messageID, reason)
	}
	result := "sent"
	if primary, ok := receipt.Primary(); ok && primary.ID != "" {
		result = "sent " + primary.ID
	}
	_ = e.store.SetSendResult(ctx, messageID, result)
	e.recordOutbound(ctx, incoming, "text", text, receipt)
	return true, nil
}

// senderDisplayName resolves the name the host shows for a message sender.
// Core's sync payload carries only the wxid, so the nickname must come from
// the store rows the names resolver backfills: the in-group alias (with remark
// and real nickname as fallbacks) in groups, the contact profile in private
// chats. A payload name that is just the wxid carries no information and is
// treated as absent.
func (e *Engine) senderDisplayName(ctx context.Context, incoming Inbound) string {
	senderID := strings.TrimSpace(incoming.SenderID)
	if name := strings.TrimSpace(incoming.SenderName); name != "" &&
		name != senderID && name != incoming.wireSenderID() {
		return name
	}
	if e.store == nil || senderID == "" {
		return ""
	}
	if incoming.RoomID != "" {
		if name, found, err := e.store.RoomMemberName(ctx, incoming.RoomID, senderID); err == nil && found {
			if name = strings.TrimSpace(name); name != "" {
				return name
			}
		}
	}
	if name, _, ok, err := e.store.Contact(ctx, senderID); err == nil && ok {
		return strings.TrimSpace(name)
	}
	return ""
}

func (e *Engine) recordOutbound(ctx context.Context, incoming Inbound, messageType, body string, receipt channel.Receipt) {
	target := targetFor(incoming)
	chatType, room := domain.ChatPrivate, ""
	if target.ChatType == channel.ChatGroup {
		chatType = domain.ChatGroup
		room = e.scopedIdentity(incoming.ChannelID, target.ID)
	}
	account, _ := e.accountFor(ctx, incoming.ChannelID)
	now := receipt.SentAt
	if now.IsZero() {
		now = time.Now()
	}
	// The host stores every platform message the adapter created. A mixed
	// reply may be several rows; the first one is the logical reply target.
	references := receipt.Messages
	if len(references) == 0 {
		references = []channel.MessageRef{{}}
	}
	conversationID := e.scopedIdentity(incoming.ChannelID, target.ID)
	keyPrefix := "out:" + conversationID
	senderID := e.scopedIdentity(incoming.ChannelID, account.ID)
	for index, reference := range references {
		key := reference.ID
		if key == "" {
			key = fmt.Sprintf("%s:%d:%d", keyPrefix, now.UnixNano(), index)
		} else {
			key = keyPrefix + ":" + key
		}
		_, _, err := e.store.SaveMessage(ctx, domain.Message{
			ChannelID:        string(incoming.ChannelID),
			ExternalID:       key,
			EventID:          incoming.EventID,
			ConversationID:   conversationID,
			ConversationName: target.Name,
			ChatType:         chatType,
			RoomID:           room,
			SenderID:         senderID,
			SenderName:       account.Name,
			Direction:        domain.DirectionOutbound,
			Kind:             string(channel.MessageKindChat),
			MessageType:      messageType,
			Body:             body,
			SendResult:       "sent",
			Timestamp:        now,
		})
		if err != nil {
			e.logger.Warn("persist outbound message", "error", err)
		}
	}
}

// targetFor turns an inbound message into the conversation the reply belongs
// to. The adapter owns ChatType, so the engine never infers it from an ID.
// Native ids are used here: the hub hands them to the platform unchanged.
func targetFor(incoming Inbound) channel.Conversation {
	if roomID := incoming.wireRoomID(); roomID != "" {
		return channel.Conversation{
			ChannelID: incoming.ChannelID, ID: roomID,
			ChatType: channel.ChatGroup, Name: incoming.RoomName,
		}
	}
	return channel.Conversation{
		ChannelID: incoming.ChannelID, ID: incoming.wireSenderID(),
		ChatType: channel.ChatPrivate, Name: incoming.SenderName,
	}
}

// quoteMessage projects the inbound message into the generic model an adapter
// needs to build a reply reference.
func quoteMessage(incoming Inbound) channel.Message {
	return channel.Message{
		Ref: channel.MessageRef{
			ChannelID: incoming.ChannelID, ID: incoming.ExternalID,
			RestoreData: incoming.RestoreData,
		},
		Kind:     incoming.Kind,
		Segments: incoming.Segments,
		Quote:    incoming.Quote,
	}
}

func conversationID(incoming Inbound) string {
	if incoming.RoomID != "" {
		return incoming.RoomID
	}
	return incoming.SenderID
}

func conversationView(incoming Inbound, noMention bool) domain.Conversation {
	return domain.Conversation{
		ID: conversationID(incoming), ChatType: incoming.ChatType,
		Title: strings.TrimSpace(incoming.RoomName), NoMention: noMention,
	}
}

func messageView(incoming Inbound, account channel.Account) domain.MessageView {
	var raw json.RawMessage
	if incoming.Passthrough != nil && json.Valid(incoming.Passthrough.Data) {
		raw = incoming.Passthrough.Data
	}
	return domain.MessageView{
		ID: incoming.ExternalID, Type: incoming.MessageType, Text: incoming.Body,
		Timestamp: incoming.Timestamp, Raw: raw,
	}
}

func buildInvocation(incoming Inbound, account channel.Account, tokens []string, owner bool) pluginabi.Invocation {
	timestamp := incoming.Timestamp
	if timestamp.IsZero() {
		timestamp = time.Now()
	}
	message := &pluginabi.Message{
		Type:      pluginMessageType(incoming.MessageType),
		Content:   incoming.Body,
		Raw:       passthroughBytes(incoming.Passthrough),
		Timestamp: timestamp,
	}
	message.ID, _ = strconv.ParseUint(incoming.ExternalID, 10, 64)
	if roomID := incoming.wireRoomID(); roomID != "" {
		message.Sender = pluginabi.Contact{Username: roomID, Kind: pluginabi.ContactRoom}
		message.Receiver = pluginabi.Contact{Username: account.ID, Nickname: account.Name, Kind: pluginabi.ContactSelf}
		message.Member = &pluginabi.Member{
			Username: incoming.wireSenderID(), Chatroom: roomID,
			DisplayName: incoming.SenderName, Nickname: incoming.SenderName,
		}
	} else {
		message.Sender = pluginabi.Contact{Username: incoming.wireSenderID(), Nickname: incoming.SenderName, Kind: pluginabi.ContactPersonal}
		message.Receiver = pluginabi.Contact{Username: account.ID, Nickname: account.Name, Kind: pluginabi.ContactSelf}
	}
	return pluginabi.Invocation{
		Tokens: append([]string(nil), tokens...), Raw: incoming.Body,
		Message: message, Owner: owner,
	}
}

func pluginMessageType(value string) pluginabi.MessageType {
	switch value {
	case "image":
		return pluginabi.MessageImage
	case "voice":
		return pluginabi.MessageVoice
	case "video":
		return pluginabi.MessageVideo
	case "file":
		return pluginabi.MessageFile
	case "text", "mixed":
		return pluginabi.MessageText
	default:
		return pluginabi.MessageUnknown
	}
}

func passthroughBytes(passthrough *channel.Passthrough) []byte {
	if passthrough == nil {
		return nil
	}
	return append([]byte(nil), passthrough.Data...)
}
