package protocol

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func TestCapabilitiesVoiceDeliveryRoundTrip(t *testing.T) {
	caps := channel.Capabilities{
		Receive: channel.ReceiveCapabilities{VoiceDelivery: "file"},
	}
	wire := CapabilitiesFromChannel(caps)
	if wire.Receive.VoiceDelivery != "file" {
		t.Fatalf("wire voiceDelivery = %q", wire.Receive.VoiceDelivery)
	}
	encoded, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"voiceDelivery":"file"`) {
		t.Fatalf("wire json = %s", encoded)
	}
	back := wire.ToChannel()
	if back.Receive.VoiceDelivery != "file" {
		t.Fatalf("channel voiceDelivery = %q", back.Receive.VoiceDelivery)
	}
}

func TestMediaSchemaRoundTrip(t *testing.T) {
	media := channel.Media{
		Source:     channel.MediaSourceBlob,
		BlobID:     "blob_abc",
		Duration:   3,
		DurationMs: 1200,
		Encoding:   channel.EncodingSilk,
		Format:     "34",
	}
	wire := mediaToWire(media)
	encoded, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"duration":3`, `"durationMs":1200`, `"encoding":"silk"`, `"format":"34"`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("wire json = %s, missing %s", encoded, want)
		}
	}
	back, err := mediaFromWire(*wire)
	if err != nil {
		t.Fatal(err)
	}
	if back.Duration != 3 || back.DurationMs != 1200 || back.Encoding != channel.EncodingSilk || back.Format != "34" {
		t.Fatalf("round trip = %+v", back)
	}

	// Rows and frames written before the voice fields existed still read.
	var old Media
	if err := json.Unmarshal([]byte(`{"source":"blob","blobId":"blob_old","duration":2}`), &old); err != nil {
		t.Fatal(err)
	}
	converted, err := mediaFromWire(old)
	if err != nil {
		t.Fatal(err)
	}
	if converted.Duration != 2 || converted.DurationMs != 0 || converted.Encoding != "" {
		t.Fatalf("old media = %+v", converted)
	}
}
