package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestMakeThumbnailScalesLongSide(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 1000, 500))
	for x := 0; x < 1000; x += 10 {
		source.Set(x, 10, color.RGBA{R: 200, A: 255})
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, source); err != nil {
		t.Fatalf("encode: %v", err)
	}
	thumb, err := MakeThumbnail(encoded.Bytes(), 480)
	if err != nil {
		t.Fatalf("make thumbnail: %v", err)
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil {
		t.Fatalf("decode thumbnail: %v", err)
	}
	if format != "jpeg" {
		t.Fatalf("format = %q", format)
	}
	if config.Width != 480 || config.Height != 240 {
		t.Fatalf("thumb size = %dx%d", config.Width, config.Height)
	}
}

func TestMakeThumbnailRejectsBadInput(t *testing.T) {
	if _, err := MakeThumbnail(nil, 480); err == nil {
		t.Fatal("empty input should fail")
	}
	if _, err := MakeThumbnail([]byte("not an image"), 480); err == nil {
		t.Fatal("invalid input should fail")
	}
}
