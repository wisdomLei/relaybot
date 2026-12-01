package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestNormalizeImage(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 8, 8))
	source.Set(0, 0, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	normalized, err := NormalizeImage(encoded.Bytes())
	if err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if _, _, err := image.DecodeConfig(bytes.NewReader(normalized)); err != nil {
		t.Fatalf("normalized image is not decodable: %v", err)
	}
	if _, err := NormalizeImage([]byte("not an image")); err == nil {
		t.Fatal("text should be rejected")
	}
}

func TestRemainingTagsOmitsQueryTags(t *testing.T) {
	cases := []struct {
		name  string
		tags  []string
		query []string
		want  []string
	}{
		{"keeps other tags", []string{"风景", "夏天"}, []string{"风景"}, []string{"夏天"}},
		{"removes every query tag", []string{"风景", "夏天"}, []string{"风景", "夏天"}, nil},
		{"ignores case and spaces", []string{"Sky", "海"}, []string{" sky "}, []string{"海"}},
		{"no query tags", []string{"风景"}, nil, []string{"风景"}},
		{"no entry tags", nil, []string{"风景"}, nil},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			got := remainingTags(test.tags, test.query)
			if len(got) != len(test.want) {
				t.Fatalf("remainingTags(%v, %v) = %v, want %v", test.tags, test.query, got, test.want)
			}
			for i := range got {
				if got[i] != test.want[i] {
					t.Fatalf("remainingTags(%v, %v) = %v, want %v", test.tags, test.query, got, test.want)
				}
			}
		})
	}
}

func TestScaleToWidthSpansContent(t *testing.T) {
	cases := []struct {
		width, height int
		wantW, wantH  int
	}{
		{400, 300, contentWidth, 627},
		{1200, 600, contentWidth, 418},
		{400, 2000, contentWidth, 4180},
		{40, 30, contentWidth, 627},
		{0, 100, 0, 0},
	}
	for _, test := range cases {
		width, height := scaleToWidth(test.width, test.height, contentWidth)
		if width != test.wantW || height != test.wantH {
			t.Errorf("scaleToWidth(%d, %d) = %dx%d, want %dx%d",
				test.width, test.height, width, height, test.wantW, test.wantH)
		}
	}
}

func TestRenderEntriesProducesPNG(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for x := 0; x < 40; x++ {
		for y := 0; y < 30; y++ {
			source.Set(x, y, color.RGBA{R: uint8(x * 4), G: uint8(y * 4), B: 120, A: 255})
		}
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatal(err)
	}
	entries := []Entry{
		{ID: "a1", Tags: []string{"风景", "夏天"}, CreatedAt: time.Now().Add(-time.Hour), SenderName: "张三"},
		{ID: "b2", Tags: []string{"风景"}, CreatedAt: time.Now(), SenderName: "李四"},
	}
	images := [][]byte{encoded.Bytes(), encoded.Bytes()}
	output, drawn, err := RenderEntries([]string{"风景"}, entries, func(index int) ([]byte, error) {
		return images[index], nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "字体") {
			t.Skip("no CJK font available on this machine")
		}
		t.Fatalf("render: %v", err)
	}
	if drawn != len(entries) {
		t.Fatalf("drawn = %d, want %d", drawn, len(entries))
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(output))
	if err != nil || format != "png" {
		t.Fatalf("output format = %s, err = %v", format, err)
	}
	if config.Width != canvasWidth || config.Height < 200 {
		t.Fatalf("unexpected canvas %dx%d", config.Width, config.Height)
	}
}
