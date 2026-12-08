package protocol

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// Conversation is the wire form of channel.Conversation.
type Conversation struct {
	ChannelID string `json:"channelId"`
	ID        string `json:"id"`
	ChatType  string `json:"chatType"`
	Name      string `json:"name,omitempty"`
}

// Actor is the wire form of channel.Actor.
type Actor struct {
	ChannelID string `json:"channelId"`
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
}

// Account is the wire form of channel.Account.
type Account struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Online bool   `json:"online"`
}

// AccountStatus is the wire form of channel.AccountStatus.
type AccountStatus struct {
	Account Account   `json:"account"`
	State   string    `json:"state"`
	Reason  string    `json:"reason,omitempty"`
	Since   time.Time `json:"since,omitempty"`
}

// MessageRef is the wire form of channel.MessageRef. RestoreData stays opaque
// to the host and to extensions.
type MessageRef struct {
	ChannelID   string          `json:"channelId"`
	ID          string          `json:"id"`
	RestoreData json.RawMessage `json:"restoreData,omitempty"`
}

// Segment is the wire form of channel.Segment. Text and media share one
// ordered list, so mixed content needs no special shape.
type Segment struct {
	Type  string `json:"type"`
	Text  string `json:"text,omitempty"`
	Media *Media `json:"media,omitempty"`
}

// MediaSource values are "url" and "blob".
type Media struct {
	Source     string `json:"source,omitempty"`
	URL        string `json:"url,omitempty"`
	BlobID     string `json:"blobId,omitempty"`
	Name       string `json:"name,omitempty"`
	MIME       string `json:"mime,omitempty"`
	Size       int64  `json:"size,omitempty"`
	Duration   int    `json:"duration,omitempty"`
	DurationMs int    `json:"durationMs,omitempty"`
	Encoding   string `json:"encoding,omitempty"`
	Format     string `json:"format,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
	Thumbnail  *Media `json:"thumbnail,omitempty"`
	// Data carries inline bytes for quoted-message media under the host
	// threshold. Outbound and ordinary message media leave it empty.
	Data []byte `json:"data,omitempty"`
}

// Passthrough is platform-specific content the host does not interpret.
type Passthrough struct {
	Format string          `json:"format"`
	Data   json.RawMessage `json:"data"`
}

// Quote is the wire form of channel.Quote.
type Quote struct {
	Ref      MessageRef `json:"ref"`
	Sender   Actor      `json:"sender"`
	Segments []Segment  `json:"segments,omitempty"`
	Text     string     `json:"text,omitempty"`
}

// Message is the wire form of channel.Message.
//
// MentionedBot and QuotedBot are accepted for older adapters but the host does
// not use them for wake decisions; it derives those from the channel's bot
// account, the ordered mentions and Quote.Sender.
type Message struct {
	Ref          MessageRef   `json:"ref"`
	Segments     []Segment    `json:"segments,omitempty"`
	Mentions     []Actor      `json:"mentions,omitempty"`
	MentionedBot bool         `json:"mentionedBot,omitempty"`
	QuotedBot    bool         `json:"quotedBot,omitempty"`
	ReplyTo      *MessageRef  `json:"replyTo,omitempty"`
	Quote        *Quote       `json:"quote,omitempty"`
	Passthrough  *Passthrough `json:"passthrough,omitempty"`
}

// RecallNotice is the wire form of channel.RecallNotice.
type RecallNotice struct {
	Message  MessageRef `json:"message"`
	Sender   Actor      `json:"sender,omitempty"`
	Operator Actor      `json:"operator,omitempty"`
	Reason   string     `json:"reason,omitempty"`
}

// Event is the wire form of channel.Event.
type Event struct {
	ID           string          `json:"id"`
	ChannelID    string          `json:"channelId"`
	Type         string          `json:"type"`
	OccurredAt   time.Time       `json:"occurredAt"`
	Sequence     string          `json:"sequence,omitempty"`
	Conversation Conversation    `json:"conversation"`
	Sender       Actor           `json:"sender"`
	Message      *Message        `json:"message,omitempty"`
	Account      *AccountStatus  `json:"account,omitempty"`
	Recall       *RecallNotice   `json:"recall,omitempty"`
	Raw          json.RawMessage `json:"raw,omitempty"`
}

// EventBatch is the body of POST /v1/sessions/{id}/events.
type EventBatch struct {
	Events []Event `json:"events"`
}

// Outbound is the wire form of channel.Outbound.
type Outbound struct {
	Target         Conversation    `json:"target"`
	Segments       []Segment       `json:"segments,omitempty"`
	Mentions       []string        `json:"mentions,omitempty"`
	ReplyTo        *MessageRef     `json:"replyTo,omitempty"`
	Passthrough    *Passthrough    `json:"passthrough,omitempty"`
	IdempotencyKey string          `json:"idempotencyKey,omitempty"`
	RestoreData    json.RawMessage `json:"restoreData,omitempty"`
}

// Receipt is the wire form of channel.Receipt.
type Receipt struct {
	Messages    []MessageRef    `json:"messages"`
	SentAt      time.Time       `json:"sentAt"`
	Outcome     string          `json:"outcome"`
	RestoreData json.RawMessage `json:"restoreData,omitempty"`
}

// RecallRequest is the wire form of channel.RecallRequest.
type RecallRequest struct {
	Target  Conversation `json:"target"`
	Message MessageRef   `json:"message"`
	Reason  string       `json:"reason,omitempty"`
}

// ManageRequest is the wire form of channel.ManageRequest.
type ManageRequest struct {
	Target   Conversation `json:"target"`
	Action   string       `json:"action"`
	Members  []string     `json:"members,omitempty"`
	Text     string       `json:"text,omitempty"`
	Duration int          `json:"duration,omitempty"`
	Reason   string       `json:"reason,omitempty"`
}

// GroupMember is the wire form of channel.GroupMember.
type GroupMember struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}

// ManageResult is the wire form of channel.ManageResult.
type ManageResult struct {
	Affected []string      `json:"affected,omitempty"`
	Members  []GroupMember `json:"members,omitempty"`
}

// --- conversions -----------------------------------------------------------

// EventToWire converts a host event into its wire form.
func EventToWire(event channel.Event) Event {
	wire := Event{
		ID:         event.ID,
		ChannelID:  string(event.ChannelID),
		Type:       string(event.Type),
		OccurredAt: event.OccurredAt,
		Sequence:   event.Sequence,
		Conversation: Conversation{
			ChannelID: string(event.Conversation.ChannelID),
			ID:        event.Conversation.ID,
			ChatType:  string(event.Conversation.ChatType),
			Name:      event.Conversation.Name,
		},
		Sender: Actor{
			ChannelID: string(event.Sender.ChannelID),
			ID:        event.Sender.ID,
			Name:      event.Sender.Name,
		},
	}
	if len(event.Raw) > 0 {
		wire.Raw = event.Raw
	}
	if event.Message != nil {
		wire.Message = messageToWire(*event.Message)
	}
	if event.Account != nil {
		wire.Account = accountStatusToWire(*event.Account)
	}
	if event.Recall != nil {
		wire.Recall = recallNoticeToWire(*event.Recall)
	}
	return wire
}

func recallNoticeToWire(notice channel.RecallNotice) *RecallNotice {
	return &RecallNotice{
		Message:  refToWire(notice.Message),
		Sender:   actorToWire(notice.Sender),
		Operator: actorToWire(notice.Operator),
		Reason:   notice.Reason,
	}
}

func recallNoticeFromWire(wire RecallNotice) channel.RecallNotice {
	return channel.RecallNotice{
		Message:  refFromWire(wire.Message),
		Sender:   actorFromWire(wire.Sender),
		Operator: actorFromWire(wire.Operator),
		Reason:   wire.Reason,
	}
}

// EventFromWire converts a wire event into the host model.
func EventFromWire(wire Event) (channel.Event, error) {
	if wire.ID == "" {
		return channel.Event{}, fmt.Errorf("protocol: event has no id")
	}
	if wire.ChannelID == "" {
		return channel.Event{}, fmt.Errorf("protocol: event %q has no channel id", wire.ID)
	}
	event := channel.Event{
		ID:         wire.ID,
		ChannelID:  channel.ChannelID(wire.ChannelID),
		Type:       channel.EventType(wire.Type),
		OccurredAt: wire.OccurredAt,
		Sequence:   wire.Sequence,
		Conversation: channel.Conversation{
			ChannelID: channel.ChannelID(wire.Conversation.ChannelID),
			ID:        wire.Conversation.ID,
			ChatType:  channel.ChatType(wire.Conversation.ChatType),
			Name:      wire.Conversation.Name,
		},
		Sender: channel.Actor{
			ChannelID: channel.ChannelID(wire.Sender.ChannelID),
			ID:        wire.Sender.ID,
			Name:      wire.Sender.Name,
		},
	}
	if wire.Raw != nil {
		event.Raw = wire.Raw
	}
	if wire.Message != nil {
		message, err := messageFromWire(*wire.Message)
		if err != nil {
			return channel.Event{}, fmt.Errorf("protocol: event %q: %w", wire.ID, err)
		}
		event.Message = &message
	}
	if wire.Account != nil {
		status := accountStatusFromWire(*wire.Account)
		event.Account = &status
	}
	if wire.Recall != nil {
		notice := recallNoticeFromWire(*wire.Recall)
		event.Recall = &notice
	}
	return event, nil
}

func messageToWire(message channel.Message) *Message {
	wire := &Message{
		Ref:          refToWire(message.Ref),
		MentionedBot: message.MentionedBot,
		QuotedBot:    message.QuotedBot,
	}
	for _, segment := range message.Segments {
		wire.Segments = append(wire.Segments, segmentToWire(segment))
	}
	for _, mention := range message.Mentions {
		wire.Mentions = append(wire.Mentions, Actor{
			ChannelID: string(mention.ChannelID),
			ID:        mention.ID,
			Name:      mention.Name,
		})
	}
	if message.ReplyTo != nil {
		ref := refToWire(*message.ReplyTo)
		wire.ReplyTo = &ref
	}
	if message.Quote != nil {
		quote := quoteToWire(*message.Quote)
		wire.Quote = &quote
	}
	if message.Passthrough != nil {
		wire.Passthrough = &Passthrough{Format: message.Passthrough.Format, Data: message.Passthrough.Data}
	}
	return wire
}

func quoteToWire(quote channel.Quote) Quote {
	wire := Quote{
		Ref:    refToWire(quote.Ref),
		Sender: actorToWire(quote.Sender),
		Text:   quote.Text,
	}
	for _, segment := range quote.Segments {
		wire.Segments = append(wire.Segments, segmentToWire(segment))
	}
	return wire
}

func quoteFromWire(wire Quote) (channel.Quote, error) {
	quote := channel.Quote{
		Ref:    refFromWire(wire.Ref),
		Sender: actorFromWire(wire.Sender),
		Text:   wire.Text,
	}
	for _, segment := range wire.Segments {
		converted, err := segmentFromWire(segment)
		if err != nil {
			return channel.Quote{}, err
		}
		quote.Segments = append(quote.Segments, converted)
	}
	return quote, nil
}

func actorToWire(actor channel.Actor) Actor {
	return Actor{
		ChannelID: string(actor.ChannelID),
		ID:        actor.ID,
		Name:      actor.Name,
	}
}

func actorFromWire(wire Actor) channel.Actor {
	return channel.Actor{
		ChannelID: channel.ChannelID(wire.ChannelID),
		ID:        wire.ID,
		Name:      wire.Name,
	}
}

func messageFromWire(wire Message) (channel.Message, error) {
	message := channel.Message{
		Ref:          refFromWire(wire.Ref),
		MentionedBot: wire.MentionedBot,
		QuotedBot:    wire.QuotedBot,
	}
	for _, segment := range wire.Segments {
		converted, err := segmentFromWire(segment)
		if err != nil {
			return channel.Message{}, err
		}
		message.Segments = append(message.Segments, converted)
	}
	for _, mention := range wire.Mentions {
		message.Mentions = append(message.Mentions, channel.Actor{
			ChannelID: channel.ChannelID(mention.ChannelID),
			ID:        mention.ID,
			Name:      mention.Name,
		})
	}
	if wire.ReplyTo != nil {
		ref := refFromWire(*wire.ReplyTo)
		message.ReplyTo = &ref
	}
	if wire.Quote != nil {
		quote, err := quoteFromWire(*wire.Quote)
		if err != nil {
			return channel.Message{}, err
		}
		message.Quote = &quote
	}
	if wire.Passthrough != nil {
		message.Passthrough = &channel.Passthrough{Format: wire.Passthrough.Format, Data: wire.Passthrough.Data}
	}
	return message, nil
}

// OutboundToWire converts a host outbound request into its wire form.
func OutboundToWire(outbound channel.Outbound) Outbound {
	wire := Outbound{
		Target: Conversation{
			ChannelID: string(outbound.Target.ChannelID),
			ID:        outbound.Target.ID,
			ChatType:  string(outbound.Target.ChatType),
			Name:      outbound.Target.Name,
		},
		Mentions:       outbound.Mentions,
		IdempotencyKey: outbound.IdempotencyKey,
	}
	if len(outbound.RestoreData) > 0 {
		wire.RestoreData = outbound.RestoreData
	}
	if outbound.ReplyTo != nil {
		ref := refToWire(*outbound.ReplyTo)
		wire.ReplyTo = &ref
	}
	if outbound.Passthrough != nil {
		wire.Passthrough = &Passthrough{Format: outbound.Passthrough.Format, Data: outbound.Passthrough.Data}
	}
	for _, segment := range outbound.Segments {
		wire.Segments = append(wire.Segments, segmentToWire(segment))
	}
	return wire
}

// OutboundFromWire converts a wire outbound request into the host model.
func OutboundFromWire(wire Outbound) (channel.Outbound, error) {
	outbound := channel.Outbound{
		Target: channel.Conversation{
			ChannelID: channel.ChannelID(wire.Target.ChannelID),
			ID:        wire.Target.ID,
			ChatType:  channel.ChatType(wire.Target.ChatType),
			Name:      wire.Target.Name,
		},
		Mentions:       wire.Mentions,
		IdempotencyKey: wire.IdempotencyKey,
	}
	if wire.RestoreData != nil {
		outbound.RestoreData = wire.RestoreData
	}
	if wire.ReplyTo != nil {
		ref := refFromWire(*wire.ReplyTo)
		outbound.ReplyTo = &ref
	}
	if wire.Passthrough != nil {
		outbound.Passthrough = &channel.Passthrough{Format: wire.Passthrough.Format, Data: wire.Passthrough.Data}
	}
	for _, segment := range wire.Segments {
		converted, err := segmentFromWire(segment)
		if err != nil {
			return channel.Outbound{}, err
		}
		outbound.Segments = append(outbound.Segments, converted)
	}
	return outbound, nil
}

// ReceiptToWire converts a host receipt into its wire form.
func ReceiptToWire(receipt channel.Receipt) Receipt {
	wire := Receipt{
		SentAt:  receipt.SentAt,
		Outcome: string(receipt.Outcome),
	}
	if len(receipt.RestoreData) > 0 {
		wire.RestoreData = receipt.RestoreData
	}
	for _, reference := range receipt.Messages {
		wire.Messages = append(wire.Messages, refToWire(reference))
	}
	return wire
}

// ReceiptFromWire converts a wire receipt into the host model.
func ReceiptFromWire(wire Receipt) (channel.Receipt, error) {
	receipt := channel.Receipt{
		SentAt:  wire.SentAt,
		Outcome: channel.Outcome(wire.Outcome),
	}
	if wire.RestoreData != nil {
		receipt.RestoreData = wire.RestoreData
	}
	for _, reference := range wire.Messages {
		receipt.Messages = append(receipt.Messages, refFromWire(reference))
	}
	return receipt, nil
}

// RecallToWire converts a recall request into its wire form.
func RecallToWire(request channel.RecallRequest) RecallRequest {
	return RecallRequest{
		Target: Conversation{
			ChannelID: string(request.Target.ChannelID),
			ID:        request.Target.ID,
			ChatType:  string(request.Target.ChatType),
			Name:      request.Target.Name,
		},
		Message: refToWire(request.Message),
		Reason:  request.Reason,
	}
}

// RecallFromWire converts a wire recall request into the host model.
func RecallFromWire(wire RecallRequest) channel.RecallRequest {
	return channel.RecallRequest{
		Target: channel.Conversation{
			ChannelID: channel.ChannelID(wire.Target.ChannelID),
			ID:        wire.Target.ID,
			ChatType:  channel.ChatType(wire.Target.ChatType),
			Name:      wire.Target.Name,
		},
		Message: refFromWire(wire.Message),
		Reason:  wire.Reason,
	}
}

// ManageToWire converts a group management request into its wire form.
func ManageToWire(request channel.ManageRequest) ManageRequest {
	return ManageRequest{
		Target: Conversation{
			ChannelID: string(request.Target.ChannelID),
			ID:        request.Target.ID,
			ChatType:  string(request.Target.ChatType),
			Name:      request.Target.Name,
		},
		Action:   string(request.Action),
		Members:  request.Members,
		Text:     request.Text,
		Duration: request.Duration,
		Reason:   request.Reason,
	}
}

// ManageFromWire converts a wire management request into the host model.
func ManageFromWire(wire ManageRequest) channel.ManageRequest {
	return channel.ManageRequest{
		Target: channel.Conversation{
			ChannelID: channel.ChannelID(wire.Target.ChannelID),
			ID:        wire.Target.ID,
			ChatType:  channel.ChatType(wire.Target.ChatType),
			Name:      wire.Target.Name,
		},
		Action:   channel.ManageAction(wire.Action),
		Members:  wire.Members,
		Text:     wire.Text,
		Duration: wire.Duration,
		Reason:   wire.Reason,
	}
}

// ManageResultToWire converts a management outcome into its wire form.
func ManageResultToWire(result channel.ManageResult) ManageResult {
	wire := ManageResult{Affected: result.Affected}
	for _, member := range result.Members {
		wire.Members = append(wire.Members, GroupMember{
			ID: member.ID, Name: member.Name, DisplayName: member.DisplayName,
		})
	}
	return wire
}

// ManageResultFromWire converts a wire management outcome into the host model.
func ManageResultFromWire(wire ManageResult) channel.ManageResult {
	result := channel.ManageResult{Affected: wire.Affected}
	for _, member := range wire.Members {
		result.Members = append(result.Members, channel.GroupMember{
			ID: member.ID, Name: member.Name, DisplayName: member.DisplayName,
		})
	}
	return result
}

// CapabilitiesFromChannel converts the host capability matrix into wire form.
func CapabilitiesFromChannel(capabilities channel.Capabilities) Capabilities {
	return Capabilities{
		Send: SendCapabilities{
			Text:        capToWire(capabilities.Send.Text),
			Mention:     capToWire(capabilities.Send.Mention),
			Reply:       capToWire(capabilities.Send.Reply),
			Image:       capToWire(capabilities.Send.Image),
			File:        capToWire(capabilities.Send.File),
			Voice:       capToWire(capabilities.Send.Voice),
			Video:       capToWire(capabilities.Send.Video),
			PassThrough: capToWire(capabilities.Send.PassThrough),
		},
		Receive: ReceiveCapabilities{
			Text:          capToWire(capabilities.Receive.Text),
			Image:         capToWire(capabilities.Receive.Image),
			File:          capToWire(capabilities.Receive.File),
			Voice:         capToWire(capabilities.Receive.Voice),
			Video:         capToWire(capabilities.Receive.Video),
			Quote:         capToWire(capabilities.Receive.Quote),
			Mention:       capToWire(capabilities.Receive.Mention),
			VoiceDelivery: capabilities.Receive.VoiceDelivery,
		},
		Session: SessionCapabilities{RecallOwn: capToWire(capabilities.Session.RecallOwn)},
		Manage: ManageCapabilities{
			Invite:      capToWire(capabilities.Manage.Invite),
			Remove:      capToWire(capabilities.Manage.Remove),
			Mute:        capToWire(capabilities.Manage.Mute),
			Unmute:      capToWire(capabilities.Manage.Unmute),
			MuteAll:     capToWire(capabilities.Manage.MuteAll),
			UnmuteAll:   capToWire(capabilities.Manage.UnmuteAll),
			Announce:    capToWire(capabilities.Manage.Announce),
			SetAdmin:    capToWire(capabilities.Manage.SetAdmin),
			RemoveAdmin: capToWire(capabilities.Manage.RemoveAdmin),
			Rename:      capToWire(capabilities.Manage.Rename),
			Leave:       capToWire(capabilities.Manage.Leave),
			ListMembers: capToWire(capabilities.Manage.ListMembers),
		},
	}
}

// ToChannel converts the wire matrix back into the host model.
func (c Capabilities) ToChannel() channel.Capabilities {
	return channel.Capabilities{
		Send: channel.SendCapabilities{
			Text:        capFromWire(c.Send.Text),
			Mention:     capFromWire(c.Send.Mention),
			Reply:       capFromWire(c.Send.Reply),
			Image:       capFromWire(c.Send.Image),
			File:        capFromWire(c.Send.File),
			Voice:       capFromWire(c.Send.Voice),
			Video:       capFromWire(c.Send.Video),
			PassThrough: capFromWire(c.Send.PassThrough),
		},
		Receive: channel.ReceiveCapabilities{
			Text:          capFromWire(c.Receive.Text),
			Image:         capFromWire(c.Receive.Image),
			File:          capFromWire(c.Receive.File),
			Voice:         capFromWire(c.Receive.Voice),
			Video:         capFromWire(c.Receive.Video),
			Quote:         capFromWire(c.Receive.Quote),
			Mention:       capFromWire(c.Receive.Mention),
			VoiceDelivery: c.Receive.VoiceDelivery,
		},
		Session: channel.SessionCapabilities{RecallOwn: capFromWire(c.Session.RecallOwn)},
		Manage: channel.ManageCapabilities{
			Invite:      capFromWire(c.Manage.Invite),
			Remove:      capFromWire(c.Manage.Remove),
			Mute:        capFromWire(c.Manage.Mute),
			Unmute:      capFromWire(c.Manage.Unmute),
			MuteAll:     capFromWire(c.Manage.MuteAll),
			UnmuteAll:   capFromWire(c.Manage.UnmuteAll),
			Announce:    capFromWire(c.Manage.Announce),
			SetAdmin:    capFromWire(c.Manage.SetAdmin),
			RemoveAdmin: capFromWire(c.Manage.RemoveAdmin),
			Rename:      capFromWire(c.Manage.Rename),
			Leave:       capFromWire(c.Manage.Leave),
			ListMembers: capFromWire(c.Manage.ListMembers),
		},
	}
}

func capToWire(capability channel.Capability) Capability {
	wire := Capability{Support: string(capability.Support), Reason: capability.Reason}
	if capability.Constraints != nil {
		wire.Constraints = constraintsToWire(*capability.Constraints)
	}
	return wire
}

func capFromWire(capability Capability) channel.Capability {
	result := channel.Capability{
		Support: channel.Support(capability.Support),
		Reason:  capability.Reason,
	}
	if capability.Constraints != nil {
		result.Constraints = constraintsFromWire(*capability.Constraints)
	}
	return result
}

func constraintsToWire(constraints channel.Constraints) *Constraints {
	wire := &Constraints{
		MaxBytes:             constraints.MaxBytes,
		MaxDuration:          constraints.MaxDuration,
		MaxSegments:          constraints.MaxSegments,
		MaxTargets:           constraints.MaxTargets,
		RequiresPublicURL:    constraints.RequiresPublicURL,
		RequiresPlatformRole: constraints.RequiresPlatformRole,
	}
	for _, chatType := range constraints.ChatTypes {
		wire.ChatTypes = append(wire.ChatTypes, string(chatType))
	}
	for _, source := range constraints.MediaSources {
		wire.MediaSources = append(wire.MediaSources, string(source))
	}
	wire.Formats = append(wire.Formats, constraints.Formats...)
	return wire
}

func constraintsFromWire(wire Constraints) *channel.Constraints {
	constraints := &channel.Constraints{
		MaxBytes:             wire.MaxBytes,
		MaxDuration:          wire.MaxDuration,
		MaxSegments:          wire.MaxSegments,
		MaxTargets:           wire.MaxTargets,
		RequiresPublicURL:    wire.RequiresPublicURL,
		RequiresPlatformRole: wire.RequiresPlatformRole,
	}
	for _, chatType := range wire.ChatTypes {
		constraints.ChatTypes = append(constraints.ChatTypes, channel.ChatType(chatType))
	}
	for _, source := range wire.MediaSources {
		constraints.MediaSources = append(constraints.MediaSources, channel.MediaSource(source))
	}
	constraints.Formats = append(constraints.Formats, wire.Formats...)
	return constraints
}

// SegmentsToWire converts host segments into wire segments.
func SegmentsToWire(segments []channel.Segment) []Segment {
	if len(segments) == 0 {
		return nil
	}
	result := make([]Segment, 0, len(segments))
	for _, segment := range segments {
		result = append(result, segmentToWire(segment))
	}
	return result
}

// SegmentsFromWire converts wire segments into host segments.
func SegmentsFromWire(segments []Segment) ([]channel.Segment, error) {
	if len(segments) == 0 {
		return nil, nil
	}
	result := make([]channel.Segment, 0, len(segments))
	for _, segment := range segments {
		converted, err := segmentFromWire(segment)
		if err != nil {
			return nil, err
		}
		result = append(result, converted)
	}
	return result, nil
}

// ActorsToWire converts host actors into wire actors.
func ActorsToWire(actors []channel.Actor) []Actor {
	if len(actors) == 0 {
		return nil
	}
	result := make([]Actor, 0, len(actors))
	for _, actor := range actors {
		result = append(result, actorToWire(actor))
	}
	return result
}

// QuoteToWire converts a host quote into its wire form.
func QuoteToWire(quote channel.Quote) Quote { return quoteToWire(quote) }

func segmentToWire(segment channel.Segment) Segment {
	wire := Segment{Type: string(segment.Type), Text: segment.Text}
	if segment.Media != nil {
		wire.Media = mediaToWire(*segment.Media)
	}
	return wire
}

func segmentFromWire(wire Segment) (channel.Segment, error) {
	segment := channel.Segment{Type: channel.SegmentType(wire.Type), Text: wire.Text}
	if wire.Media != nil {
		media, err := mediaFromWire(*wire.Media)
		if err != nil {
			return channel.Segment{}, err
		}
		segment.Media = &media
	}
	return segment, nil
}

func mediaToWire(media channel.Media) *Media {
	wire := &Media{
		Source:     string(media.Source),
		URL:        media.URL,
		BlobID:     media.BlobID,
		Name:       media.Name,
		MIME:       media.MIME,
		Size:       media.Size,
		Duration:   media.Duration,
		DurationMs: media.DurationMs,
		Encoding:   media.Encoding,
		Format:     media.Format,
		Width:      media.Width,
		Height:     media.Height,
		Data:       media.Data,
	}
	if media.Thumbnail != nil {
		wire.Thumbnail = mediaToWire(*media.Thumbnail)
	}
	return wire
}

func mediaFromWire(wire Media) (channel.Media, error) {
	media := channel.Media{
		Source:     channel.MediaSource(wire.Source),
		URL:        wire.URL,
		BlobID:     wire.BlobID,
		Name:       wire.Name,
		MIME:       wire.MIME,
		Size:       wire.Size,
		Duration:   wire.Duration,
		DurationMs: wire.DurationMs,
		Encoding:   wire.Encoding,
		Format:     wire.Format,
		Width:      wire.Width,
		Height:     wire.Height,
		Data:       wire.Data,
	}
	if wire.Thumbnail != nil {
		thumbnail, err := mediaFromWire(*wire.Thumbnail)
		if err != nil {
			return channel.Media{}, err
		}
		media.Thumbnail = &thumbnail
	}
	return media, nil
}

func accountStatusToWire(status channel.AccountStatus) *AccountStatus {
	return &AccountStatus{
		Account: Account{
			ID:     status.Account.ID,
			Name:   status.Account.Name,
			Online: status.Account.Online,
		},
		State:  string(status.State),
		Reason: status.Reason,
		Since:  status.Since,
	}
}

func accountStatusFromWire(wire AccountStatus) channel.AccountStatus {
	return channel.AccountStatus{
		Account: channel.Account{ID: wire.Account.ID, Name: wire.Account.Name, Online: wire.Account.Online},
		State:   channel.AccountState(wire.State),
		Reason:  wire.Reason,
		Since:   wire.Since,
	}
}

func refToWire(ref channel.MessageRef) MessageRef {
	wire := MessageRef{ChannelID: string(ref.ChannelID), ID: ref.ID}
	if len(ref.RestoreData) > 0 {
		wire.RestoreData = ref.RestoreData
	}
	return wire
}

func refFromWire(wire MessageRef) channel.MessageRef {
	ref := channel.MessageRef{ChannelID: channel.ChannelID(wire.ChannelID), ID: wire.ID}
	if wire.RestoreData != nil {
		ref.RestoreData = wire.RestoreData
	}
	return ref
}
