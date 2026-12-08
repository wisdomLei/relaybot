package engine

import (
	"errors"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func sequenceEvent(id, conversation, sequence string) channel.Event {
	return channel.Event{
		ID:         id,
		ChannelID:  "qq:bot",
		Type:       channel.EventMessageCreated,
		Sequence:   sequence,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "qq:bot", ID: conversation, ChatType: channel.ChatGroup,
		},
		Sender: channel.Actor{ChannelID: "qq:bot", ID: "u1"},
		Message: &channel.Message{
			Ref: channel.MessageRef{ChannelID: "qq:bot", ID: id}, Segments: channel.TextSegments(id),
		},
	}
}

type recordedOrder struct {
	ids chan string
}

func newTestSequencer(window time.Duration) (*sequencer, *recordedOrder) {
	order := &recordedOrder{ids: make(chan string, 64)}
	seq := newSequencer(func(event channel.Event) { order.ids <- event.ID })
	seq.setWindow(window)
	return seq, order
}

func expectIDs(t *testing.T, order *recordedOrder, want ...string) {
	t.Helper()
	for _, expected := range want {
		select {
		case got := <-order.ids:
			if got != expected {
				t.Fatalf("processed %q, want %q", got, expected)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for %q", expected)
		}
	}
}

func TestSequencerOrdersWithinWindow(t *testing.T) {
	seq, order := newTestSequencer(40 * time.Millisecond)
	for _, event := range []channel.Event{
		sequenceEvent("m3", "room", "3"),
		sequenceEvent("m1", "room", "1"),
		sequenceEvent("m2", "room", "2"),
	} {
		if err := seq.submit(event); err != nil {
			t.Fatal(err)
		}
	}
	expectIDs(t, order, "m1", "m2", "m3")
}

func TestSequencerKeepsArrivalOrderWithoutSequence(t *testing.T) {
	seq, order := newTestSequencer(40 * time.Millisecond)
	for _, event := range []channel.Event{
		sequenceEvent("a", "room", ""),
		sequenceEvent("b", "room", ""),
		sequenceEvent("c", "room", ""),
	} {
		if err := seq.submit(event); err != nil {
			t.Fatal(err)
		}
	}
	expectIDs(t, order, "a", "b", "c")
}

func TestSequencerTreatsLowerNumberAsCounterReset(t *testing.T) {
	seq, order := newTestSequencer(20 * time.Millisecond)
	if err := seq.submit(sequenceEvent("before", "room", "10")); err != nil {
		t.Fatal(err)
	}
	expectIDs(t, order, "before")

	// The adapter restarted: the counter is back at 1. Both events of the new
	// epoch must be processed, in sequence order, and the baseline must reset.
	for _, event := range []channel.Event{
		sequenceEvent("after-2", "room", "2"),
		sequenceEvent("after-1", "room", "1"),
	} {
		if err := seq.submit(event); err != nil {
			t.Fatal(err)
		}
	}
	expectIDs(t, order, "after-1", "after-2")
}

func TestSequencerDeduplicatesWithinWindow(t *testing.T) {
	seq, order := newTestSequencer(40 * time.Millisecond)
	event := sequenceEvent("only", "room", "1")
	if err := seq.submit(event); err != nil {
		t.Fatal(err)
	}
	if err := seq.submit(event); err != nil {
		t.Fatal(err)
	}
	expectIDs(t, order, "only")
	select {
	case duplicate := <-order.ids:
		t.Fatalf("duplicate %q was processed", duplicate)
	case <-time.After(80 * time.Millisecond):
	}
}

func TestSequencerRunsConversationsInParallel(t *testing.T) {
	release := make(chan struct{})
	blocked := make(chan struct{})
	order := make(chan string, 2)
	seq := newSequencer(func(event channel.Event) {
		if event.ID == "slow" {
			close(blocked)
			<-release
		}
		order <- event.ID
	})
	seq.setWindow(0)
	defer close(release)

	if err := seq.submit(sequenceEvent("slow", "room-a", "")); err != nil {
		t.Fatal(err)
	}
	<-blocked
	if err := seq.submit(sequenceEvent("fast", "room-b", "")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-order:
		if got != "fast" {
			t.Fatalf("processed %q, want fast", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a second conversation waited for the first")
	}
}

func TestSequencerRejectsWhenGlobalBufferIsFull(t *testing.T) {
	release := make(chan struct{})
	seq := newSequencer(func(channel.Event) { <-release })
	seq.setWindow(0)
	// A tiny global budget: each conversation stays well under its own lane
	// limit, so only the shared quota can reject.
	seq.globalLimit = 2

	if err := seq.submit(sequenceEvent("g1", "room-a", "")); err != nil {
		t.Fatal(err)
	}
	if err := seq.submit(sequenceEvent("g2", "room-b", "")); err != nil {
		t.Fatal(err)
	}
	if err := seq.submit(sequenceEvent("g3", "room-c", "")); !errors.Is(err, channel.ErrBackpressure) {
		t.Fatalf("submit error = %v, want backpressure", err)
	}

	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := seq.submit(sequenceEvent("g4", "room-d", ""))
		if err == nil {
			return
		}
		if !errors.Is(err, channel.ErrBackpressure) {
			t.Fatalf("submit error = %v, want nil or backpressure", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("global quota was not released after processing finished")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSequencerRejectsWhenLaneIsFull(t *testing.T) {
	release := make(chan struct{})
	seq := newSequencer(func(channel.Event) { <-release })
	seq.setWindow(0)
	defer close(release)
	// The worker takes the first event and blocks in process; every further
	// no-sequence event fills the ready queue until the lane rejects.
	var last error
	for index := 0; index < laneBufferLimit+64; index++ {
		last = seq.submit(sequenceEvent("evt", "room", ""))
		if last != nil {
			break
		}
	}
	if !errors.Is(last, channel.ErrBackpressure) {
		t.Fatalf("submit error = %v, want backpressure", last)
	}
}
