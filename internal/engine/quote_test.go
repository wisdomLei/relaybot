package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

type mapBlobStore struct {
	data map[string][]byte
}

func (s *mapBlobStore) Put(context.Context, []byte, channel.BlobMeta) (channel.Blob, error) {
	return channel.Blob{}, errors.New("not implemented")
}

func (s *mapBlobStore) Open(_ context.Context, id string) (io.ReadCloser, error) {
	data, ok := s.data[id]
	if !ok {
		return nil, channel.ErrNotFound
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func TestInlineQuoteMediaUnderThreshold(t *testing.T) {
	env := newTestEnv(t)
	env.engine.SetBlobStore(&mapBlobStore{data: map[string][]byte{
		"blob_a": []byte("hello"),
		"blob_b": []byte("world"),
	}})
	quote := &channel.Quote{
		Segments: []channel.Segment{
			{Type: channel.SegmentText, Text: "看图"},
			{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceBlob, BlobID: "blob_a", MIME: "image/png",
			}},
			{Type: channel.SegmentFile, Media: &channel.Media{
				Source: channel.MediaSourceBlob, BlobID: "blob_b",
			}},
		},
	}
	got := env.engine.inlineQuoteMedia(context.Background(), quote)
	if string(got.Segments[1].Media.Data) != "hello" || string(got.Segments[2].Media.Data) != "world" {
		t.Fatalf("quote media was not inlined: %+v", got.Segments)
	}
	if len(quote.Segments[1].Media.Data) != 0 {
		t.Fatal("inlineQuoteMedia mutated the caller's quote")
	}
}

func TestInlineQuoteMediaOverThresholdStaysBlob(t *testing.T) {
	env := newTestEnv(t)
	large := bytes.Repeat([]byte("x"), quoteInlineLimit+1)
	env.engine.SetBlobStore(&mapBlobStore{data: map[string][]byte{"blob_big": large}})
	quote := &channel.Quote{Segments: []channel.Segment{{
		Type:  channel.SegmentFile,
		Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: "blob_big"},
	}}}
	got := env.engine.inlineQuoteMedia(context.Background(), quote)
	if got != quote {
		t.Fatal("oversized quote should keep its original blob references")
	}
	if len(got.Segments[0].Media.Data) != 0 {
		t.Fatal("oversized quote must not carry partial inline data")
	}
}
