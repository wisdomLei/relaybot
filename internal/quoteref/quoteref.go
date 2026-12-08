// Package quoteref resolves a quoted message's media from the stored original
// message it refers to.
//
// Adapters do not always receive usable media for a reply: the WeChat protocol,
// for example, gives a reply only an encrypted CDN reference, so the quote
// arrives as text with no blob. The host has usually already stored the
// original message with a permanent blob, so the quote can be completed from
// local history instead of asking the adapter to re-fetch it.
package quoteref

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/domain"
)

// MessageLookup loads one stored message by channel and its platform external
// id. store.Store.MessageByExternalID satisfies it.
type MessageLookup func(ctx context.Context, channelID, externalID string) (domain.Message, bool, error)

// Accept decides whether a referenced message may supply media. A nil Accept
// accepts every message.
type Accept func(domain.Message) bool

// HasBlobMedia reports whether any segment references a stored blob.
func HasBlobMedia(segments []channel.Segment) bool {
	for _, segment := range segments {
		if segment.Media != nil && segment.Media.Source == channel.MediaSourceBlob && segment.Media.BlobID != "" {
			return true
		}
	}
	return false
}

// BlobMediaSegments returns the segments that reference a stored blob, in their
// original order. Text and URL-backed segments are skipped: only blobs are
// readable through the host's signed download path.
func BlobMediaSegments(segments []channel.Segment) []channel.Segment {
	var result []channel.Segment
	for _, segment := range segments {
		if segment.Media == nil || segment.Media.Source != channel.MediaSourceBlob || segment.Media.BlobID == "" {
			continue
		}
		result = append(result, segment)
	}
	return result
}

// ExternalIDCandidates lists the external id shapes a quote reference may use,
// most specific first. The host scopes ids as "<channelId>/<externalId>", and
// an external id may itself contain '/', so the channel prefix is stripped
// before falling back to the last path segment and the raw value.
func ExternalIDCandidates(channelID, refID string) []string {
	refID = strings.TrimSpace(refID)
	if refID == "" {
		return nil
	}
	candidates := make([]string, 0, 3)
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		for _, existing := range candidates {
			if existing == value {
				return
			}
		}
		candidates = append(candidates, value)
	}
	trimmed := refID
	if channelID = strings.TrimSpace(channelID); channelID != "" {
		prefix := channelID + "/"
		if strings.HasPrefix(trimmed, prefix) {
			trimmed = strings.TrimPrefix(trimmed, prefix)
		}
	}
	add(trimmed)
	add(refID)
	if index := strings.LastIndex(refID, "/"); index >= 0 {
		add(refID[index+1:])
	}
	return candidates
}

// Resolve returns quote.Segments completed with the referenced message's blob
// media. The quote's own segments are kept as-is; missing media segments are
// appended and deduplicated by blob id, so a text fallback (including the
// adapter's raw reference text) is never dropped.
//
// A nil quote, a quote with media already, or a quote without a reference needs
// no lookup. When the referenced message is not stored (a reply to a message
// that predates this host) the quote is returned unchanged.
func Resolve(ctx context.Context, lookup MessageLookup, channelID string, quote *channel.Quote, accept Accept) ([]channel.Segment, error) {
	if quote == nil || quote.Ref.ID == "" || HasBlobMedia(quote.Segments) {
		return quoteSegments(quote), nil
	}
	seen := make(map[string]bool)
	for _, segment := range quote.Segments {
		if segment.Media != nil && segment.Media.BlobID != "" {
			seen[segment.Media.BlobID] = true
		}
	}
	for _, candidate := range ExternalIDCandidates(channelID, quote.Ref.ID) {
		message, found, err := lookup(ctx, channelID, candidate)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		if accept != nil && !accept(message) {
			return quoteSegments(quote), nil
		}
		extra := BlobMediaSegments(decodeSegments(message.SegmentsJSON))
		if len(extra) == 0 {
			return quoteSegments(quote), nil
		}
		segments := make([]channel.Segment, 0, len(quote.Segments)+len(extra))
		segments = append(segments, quote.Segments...)
		for _, segment := range extra {
			if seen[segment.Media.BlobID] {
				continue
			}
			seen[segment.Media.BlobID] = true
			segments = append(segments, segment)
		}
		return segments, nil
	}
	return quoteSegments(quote), nil
}

func quoteSegments(quote *channel.Quote) []channel.Segment {
	if quote == nil {
		return nil
	}
	return quote.Segments
}

func decodeSegments(raw string) []channel.Segment {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var segments []channel.Segment
	if err := json.Unmarshal([]byte(raw), &segments); err != nil {
		return nil
	}
	return segments
}
