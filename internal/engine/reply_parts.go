package engine

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"relaybot/channel"
	"relaybot/internal/domain"
)

// A rich reply is a decision that carries Parts instead of (or in addition to)
// Text. The host validates the kept list before sending anything so a bad field
// cannot leave a half-delivered reply behind. The part cap is a spam guard: a
// reply that exceeds it is truncated to the leading messages, never dropped.

const (
	maxReplyParts    = 8
	maxPartTextBytes = 8 << 10
	maxPartURLBytes  = 2048
)

// sendParts delivers a rich reply as one ordered segment list. The adapter
// decides whether that becomes one platform message or several; the host only
// persists what the adapter reports back. The part cap is a spam guard: a reply
// that exceeds it is truncated to the leading messages, never dropped.
func (e *Engine) sendParts(ctx context.Context, messageID int64, incoming Inbound, decision domain.Decision) (bool, error) {
	parts := make([]domain.ReplyPart, 0, len(decision.Parts)+1)
	if text := strings.TrimSpace(decision.Text); text != "" {
		parts = append(parts, domain.ReplyPart{Type: "text", Text: text})
	}
	parts = append(parts, decision.Parts...)
	// The cap exists to stop a runaway plugin from flooding the group, so it
	// trims the tail instead of rejecting the turn.
	truncated := 0
	if len(parts) > maxReplyParts {
		truncated = len(parts) - maxReplyParts
		parts = parts[:maxReplyParts]
	}
	if len(parts) == 0 {
		return false, e.store.MarkIgnored(ctx, messageID, "plugin_silent")
	}
	target := targetFor(incoming)
	for index, part := range parts {
		if err := validatePart(part, target); err != nil {
			_ = e.store.SetSendResult(ctx, messageID, "error: "+err.Error())
			_ = e.store.AddError(ctx, "engine.reply", fmt.Sprintf("part %d: %s", index+1, err.Error()), target.ID)
			return false, e.store.MarkIgnored(ctx, messageID, "invalid_reply")
		}
	}

	segments := make([]channel.Segment, 0, len(parts))
	for _, part := range parts {
		segments = append(segments, segmentFor(part))
	}
	mentions := sanitizeMentions(e.nativeMentions(incoming.ChannelID, decision.Mentions), target)
	request := channel.Outbound{Target: target, Segments: segments, Mentions: mentions}
	if decision.Quote && len(mentions) == 0 {
		if quoter := e.quoteReferenceFor(incoming.ChannelID); quoter != nil {
			if reference := quoter.ReplyReference(quoteMessage(incoming)); reference != nil {
				request.ReplyTo = reference.ReplyTo
				request.RestoreData = reference.RestoreData
			}
		}
	}

	receipt, err := e.sendOutbound(ctx, incoming, request)
	if err != nil {
		e.recordOutboundParts(ctx, incoming, parts, receipt)
		result := "error: " + publicError(err)
		if errors.Is(err, channel.ErrOutcomeUnknown) {
			result = "unknown: " + publicError(err)
		}
		_ = e.store.SetSendResult(ctx, messageID, result)
		_ = e.store.AddError(ctx, "engine.reply", publicError(err), target.ID)
		reason := "send_error"
		if errors.Is(err, channel.ErrUnavailable) {
			reason = "not_logged_in"
		}
		return false, e.store.MarkIgnored(ctx, messageID, reason)
	}
	e.recordOutboundParts(ctx, incoming, parts, receipt)
	if truncated > 0 && e.logger != nil {
		e.logger.Warn("reply truncated to part limit",
			"message_id", messageID, "conversation_id", target.ID,
			"limit", maxReplyParts, "dropped", truncated)
	}
	_ = e.store.SetSendResult(ctx, messageID, replySentResult(len(parts), truncated))
	return true, nil
}

// replySentResult records how much of a rich reply reached the chat. A
// non-zero truncated count tells the console that the plugin asked for more
// messages than the host allows.
func replySentResult(sent, truncated int) string {
	if truncated > 0 {
		return fmt.Sprintf("sent %d parts (truncated %d)", sent, truncated)
	}
	return fmt.Sprintf("sent %d parts", sent)
}

func sanitizeMentions(mentions []string, target channel.Conversation) []string {
	if target.ChatType != channel.ChatGroup {
		return nil
	}
	result := make([]string, 0, len(mentions))
	seen := make(map[string]bool, len(mentions))
	for _, mention := range mentions {
		mention = strings.TrimSpace(mention)
		if mention == "" || mention == "*" || seen[mention] {
			continue
		}
		seen[mention] = true
		result = append(result, mention)
		if len(result) >= 20 {
			break
		}
	}
	return result
}

func segmentFor(part domain.ReplyPart) channel.Segment {
	switch strings.ToLower(strings.TrimSpace(part.Type)) {
	case "text":
		return channel.Segment{Type: channel.SegmentText, Text: part.Text}
	case "image":
		return mediaSegment(channel.SegmentImage, part, "")
	case "file":
		return mediaSegment(channel.SegmentFile, part, part.Name)
	case "voice":
		return mediaSegment(channel.SegmentVoice, part, "")
	case "video":
		return mediaSegment(channel.SegmentVideo, part, "")
	default:
		return channel.Segment{Type: channel.SegmentType(part.Type)}
	}
}

func mediaSegment(kind channel.SegmentType, part domain.ReplyPart, name string) channel.Segment {
	media := &channel.Media{
		Source:   channel.MediaSourceURL,
		URL:      part.URL,
		Name:     name,
		Duration: part.Duration,
		Format:   part.Format,
	}
	if part.ThumbURL != "" {
		media.Thumbnail = &channel.Media{Source: channel.MediaSourceURL, URL: part.ThumbURL}
	}
	return channel.Segment{Type: kind, Media: media}
}

// recordOutboundParts persists every platform message the adapter reported. It
// zips them with the requested parts when the counts line up; extras inherit
// the last part's type, which is the best mapping available after an adapter
// split.
func (e *Engine) recordOutboundParts(ctx context.Context, incoming Inbound, parts []domain.ReplyPart, receipt channel.Receipt) {
	if len(parts) == 0 {
		// Nothing was requested, so there is no part to describe the receipt.
		e.recordOutbound(ctx, incoming, "text", "", receipt)
		return
	}
	if len(receipt.Messages) == 0 {
		e.recordOutbound(ctx, incoming, partMessageType(parts[0]), partBody(parts[0]), receipt)
		return
	}
	for index, reference := range receipt.Messages {
		part := parts[len(parts)-1]
		if index < len(parts) {
			part = parts[index]
		}
		e.recordOutbound(ctx, incoming, partMessageType(part), partBody(part),
			channel.Receipt{Messages: []channel.MessageRef{reference}, SentAt: receipt.SentAt})
	}
}

func validatePart(part domain.ReplyPart, target channel.Conversation) error {
	kind := strings.ToLower(strings.TrimSpace(part.Type))
	switch kind {
	case "text":
		if strings.TrimSpace(part.Text) == "" {
			return errors.New("text part is empty")
		}
		if len(part.Text) > maxPartTextBytes {
			return errors.New("text part is too long")
		}
	case "image", "file", "video", "voice":
		if err := validRemoteURL(part.URL); err != nil {
			return err
		}
		if kind == "video" && part.ThumbURL != "" {
			if err := validRemoteURL(part.ThumbURL); err != nil {
				return fmt.Errorf("video cover: %w", err)
			}
		}
		if strings.ContainsAny(part.Name, "\r\n\x00") || len(part.Name) > 120 {
			return errors.New("file name is invalid")
		}
		if strings.ContainsAny(part.Format, "\r\n\x00") || len(part.Format) > 12 {
			return errors.New("voice format is invalid")
		}
		if part.Duration < 0 || part.Duration > 3600 {
			return errors.New("duration is out of range")
		}
	default:
		return fmt.Errorf("unsupported reply part %q", part.Type)
	}
	return nil
}

func validRemoteURL(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return errors.New("url is empty")
	}
	if len(value) > maxPartURLBytes {
		return errors.New("url is too long")
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return errors.New("url is invalid")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("url must be http or https")
	}
	if strings.TrimSpace(parsed.Host) == "" {
		return errors.New("url has no host")
	}
	return nil
}

func partMessageType(part domain.ReplyPart) string {
	return strings.ToLower(strings.TrimSpace(part.Type))
}

func partBody(part domain.ReplyPart) string {
	switch strings.ToLower(strings.TrimSpace(part.Type)) {
	case "text":
		return part.Text
	case "image":
		return "[图片] " + part.URL
	case "file":
		return "[文件] " + nonEmptyString(part.Name, part.URL)
	case "video":
		return "[视频] " + part.URL
	case "voice":
		return "[语音] " + part.URL
	default:
		return "[" + part.Type + "]"
	}
}

func nonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
