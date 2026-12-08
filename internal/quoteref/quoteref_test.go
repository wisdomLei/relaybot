package quoteref

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/domain"
)

func segmentsJSON(t *testing.T, segments []channel.Segment) string {
	t.Helper()
	encoded, err := json.Marshal(segments)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestExternalIDCandidates(t *testing.T) {
	cases := []struct {
		name      string
		channelID string
		refID     string
		want      []string
	}{
		{
			name:      "scoped id",
			channelID: "wechat:default",
			refID:     "wechat:default/76661",
			want:      []string{"76661", "wechat:default/76661"},
		},
		{
			name:      "scoped id with slash in external id",
			channelID: "wechat:default",
			refID:     "wechat:default/a/b",
			want:      []string{"a/b", "wechat:default/a/b", "b"},
		},
		{
			name:      "raw id",
			channelID: "wechat:default",
			refID:     "76661",
			want:      []string{"76661"},
		},
		{
			name:  "empty",
			refID: "   ",
			want:  nil,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := ExternalIDCandidates(test.channelID, test.refID)
			if len(got) != len(test.want) {
				t.Fatalf("candidates = %v, want %v", got, test.want)
			}
			for index := range got {
				if got[index] != test.want[index] {
					t.Fatalf("candidates = %v, want %v", got, test.want)
				}
			}
		})
	}
}

func TestResolveSkipsLookupWhenNotNeeded(t *testing.T) {
	lookups := 0
	lookup := func(context.Context, string, string) (domain.Message, bool, error) {
		lookups++
		return domain.Message{}, false, nil
	}
	ctx := context.Background()

	// No reference at all.
	segments, err := Resolve(ctx, lookup, "wechat:default", &channel.Quote{
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "无引用"}},
	}, nil)
	if err != nil || len(segments) != 1 {
		t.Fatalf("segments = %+v err = %v", segments, err)
	}
	// A quote that already carries blob media must keep it untouched.
	quote := &channel.Quote{
		Ref: channel.MessageRef{ID: "wechat:default/76661"},
		Segments: []channel.Segment{{Type: channel.SegmentImage, Media: &channel.Media{
			Source: channel.MediaSourceBlob, BlobID: "blob_quote",
		}}},
	}
	segments, err = Resolve(ctx, lookup, "wechat:default", quote, nil)
	if err != nil || len(segments) != 1 || segments[0].Media.BlobID != "blob_quote" {
		t.Fatalf("segments = %+v err = %v", segments, err)
	}
	if lookups != 0 {
		t.Fatalf("performed %d unnecessary lookups", lookups)
	}
}

func TestResolveBackfillsMediaAndKeepsText(t *testing.T) {
	original := domain.Message{
		ConversationID: "conv-a",
		SegmentsJSON: segmentsJSON(t, []channel.Segment{
			{Type: channel.SegmentText, Text: "原图说明"},
			{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceBlob, BlobID: "blob_original", MIME: "image/jpeg",
			}},
		}),
	}
	lookup := func(_ context.Context, channelID, externalID string) (domain.Message, bool, error) {
		if channelID == "wechat:default" && externalID == "76661" {
			return original, true, nil
		}
		return domain.Message{}, false, nil
	}
	quote := &channel.Quote{
		Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "wechat:default/76661"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "<msg><img aeskey=... /></msg>"}},
	}
	segments, err := Resolve(context.Background(), lookup, "wechat:default", quote, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 2 {
		t.Fatalf("segments = %+v, want text + backfilled image", segments)
	}
	if segments[0].Type != channel.SegmentText || segments[0].Text != "<msg><img aeskey=... /></msg>" {
		t.Fatalf("adapter text fallback was lost: %+v", segments[0])
	}
	if segments[1].Type != channel.SegmentImage || segments[1].Media == nil || segments[1].Media.BlobID != "blob_original" {
		t.Fatalf("media not backfilled: %+v", segments[1])
	}
	// The caller's quote is not mutated.
	if len(quote.Segments) != 1 {
		t.Fatalf("Resolve mutated the caller's segments: %+v", quote.Segments)
	}
}

func TestResolveMissingOriginalKeepsQuote(t *testing.T) {
	lookup := func(context.Context, string, string) (domain.Message, bool, error) {
		return domain.Message{}, false, nil
	}
	quote := &channel.Quote{
		Ref:      channel.MessageRef{ID: "wechat:default/76661"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "原文"}},
	}
	segments, err := Resolve(context.Background(), lookup, "wechat:default", quote, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 1 || segments[0].Text != "原文" {
		t.Fatalf("segments = %+v", segments)
	}
}

func TestResolveAcceptFilterRejectsForeignMessage(t *testing.T) {
	original := domain.Message{
		ConversationID: "conv-b",
		SegmentsJSON: segmentsJSON(t, []channel.Segment{{Type: channel.SegmentImage, Media: &channel.Media{
			Source: channel.MediaSourceBlob, BlobID: "blob_foreign",
		}}}),
	}
	lookup := func(context.Context, string, string) (domain.Message, bool, error) {
		return original, true, nil
	}
	quote := &channel.Quote{
		Ref:      channel.MessageRef{ID: "wechat:default/76661"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "原文"}},
	}
	segments, err := Resolve(context.Background(), lookup, "wechat:default", quote,
		func(message domain.Message) bool { return message.ConversationID == "conv-a" })
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 1 || segments[0].Type != channel.SegmentText {
		t.Fatalf("foreign conversation media leaked: %+v", segments)
	}
}

func TestResolveDeduplicatesExistingBlob(t *testing.T) {
	original := domain.Message{
		SegmentsJSON: segmentsJSON(t, []channel.Segment{
			{Type: channel.SegmentImage, Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: "blob_same"}},
			{Type: channel.SegmentImage, Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: "blob_extra"}},
		}),
	}
	lookup := func(context.Context, string, string) (domain.Message, bool, error) {
		return original, true, nil
	}
	// The quote's segment references the same blob but is not itself a usable
	// blob source, so the lookup runs and must not append a duplicate.
	quote := &channel.Quote{
		Ref: channel.MessageRef{ID: "wechat:default/76661"},
		Segments: []channel.Segment{
			{Type: channel.SegmentImage, Media: &channel.Media{BlobID: "blob_same"}},
		},
	}
	segments, err := Resolve(context.Background(), lookup, "wechat:default", quote, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(segments) != 2 || segments[1].Media.BlobID != "blob_extra" {
		t.Fatalf("segments = %+v, want same + extra only", segments)
	}
}
