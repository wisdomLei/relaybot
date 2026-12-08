package engine

import (
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/config"
)

// Per-conversation event ordering.
//
// Adapters may attach a sequence number that reflects the platform's order but
// not the order their submissions reach the host (OneBot's counter is global to
// the adapter process, not per conversation, and a restart resets it). The
// sequencer therefore:
//
//   - processes one lane per (channel, conversation) at a time, in parallel
//     across lanes;
//   - holds sequenced events for a short reorder window (200ms default, 500ms
//     cap) and flushes them in sequence order when it expires;
//   - never waits for a missing number: gaps are normal with a global counter;
//   - treats a number below the lane's highest processed one as a counter
//     reset, flushes what is queued in arrival order and starts a new baseline;
//   - falls back to arrival order for events without a numeric sequence;
//   - deduplicates event ids held in the window.
//
// A lane that reaches the buffer limit rejects the event with
// channel.ErrBackpressure, which the extension endpoint maps to 429. A global
// budget bounds the work buffered across every lane, so many conversations
// cannot fill memory just because each lane stays under its own limit.

const (
	defaultSequenceWindow = config.DefaultSequenceWindowMs * time.Millisecond
	maxSequenceWindow     = config.MaxSequenceWindowMs * time.Millisecond
	laneBufferLimit       = 256
	// globalBufferLimit caps events that are queued or being processed across
	// all lanes. It is generous enough for bursts from many conversations while
	// keeping the host's memory bounded.
	globalBufferLimit = 4096
)

type sequencer struct {
	mu     sync.Mutex
	lanes  map[string]*lane
	window time.Duration
	// queued counts events accepted by submit but not finished processing.
	// It includes the event currently being handled by each lane worker.
	queued      int
	globalLimit int
	process     func(channel.Event)
}

type lane struct {
	key         string
	ready       []channel.Event
	pending     []pendingEvent
	seen        map[string]struct{}
	maxSequence uint64
	running     bool
	notify      chan struct{}
}

type pendingEvent struct {
	event    channel.Event
	sequence uint64
	arrival  time.Time
}

func newSequencer(process func(channel.Event)) *sequencer {
	return &sequencer{
		lanes:       make(map[string]*lane),
		window:      defaultSequenceWindow,
		globalLimit: globalBufferLimit,
		process:     process,
	}
}

// setWindow changes the reorder window. Values are clamped to [0, 500ms] so a
// misconfiguration cannot hold messages longer than the contract allows.
func (s *sequencer) setWindow(window time.Duration) {
	if window < 0 {
		window = 0
	}
	if window > maxSequenceWindow {
		window = maxSequenceWindow
	}
	s.mu.Lock()
	s.window = window
	s.mu.Unlock()
}

// conversationKey groups events that must be processed in order. Account
// status events are handled before the sequencer and never reach here.
func conversationKey(event channel.Event) string {
	conversation := strings.TrimSpace(event.Conversation.ID)
	if conversation == "" {
		conversation = strings.TrimSpace(event.Sender.ID)
	}
	return string(event.ChannelID) + "\x00" + conversation
}

// parseSequence accepts a decimal counter. Anything else (empty, negative,
// non-numeric) means "no sequence" and is processed in arrival order.
func parseSequence(value string) (uint64, bool) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, false
	}
	number, err := strconv.ParseUint(trimmed, 10, 64)
	if err != nil {
		return 0, false
	}
	return number, true
}

func (s *sequencer) submit(event channel.Event) error {
	key := conversationKey(event)
	sequence, sequenced := parseSequence(event.Sequence)

	s.mu.Lock()
	current := s.lanes[key]
	if current == nil {
		current = &lane{key: key, notify: make(chan struct{}, 1)}
		s.lanes[key] = current
	}
	if !current.running {
		current.running = true
		go s.run(current)
	}
	if len(current.ready)+len(current.pending) >= laneBufferLimit || s.queued >= s.globalLimit {
		s.mu.Unlock()
		return channel.ErrBackpressure
	}
	if !sequenced {
		current.ready = append(current.ready, event)
		s.queued++
		signal(current)
		s.mu.Unlock()
		return nil
	}
	if current.maxSequence > 0 && sequence < current.maxSequence {
		// The counter went backwards: the adapter restarted. Flush what is
		// queued in arrival order and start a new baseline with this event.
		current.ready = append(current.ready, pendingInArrivalOrder(current.pending)...)
		current.pending = nil
		current.seen = nil
		current.maxSequence = 0
	}
	if event.ID != "" {
		if current.seen == nil {
			current.seen = make(map[string]struct{})
		}
		if _, duplicate := current.seen[event.ID]; duplicate {
			s.mu.Unlock()
			return nil
		}
		current.seen[event.ID] = struct{}{}
	}
	current.pending = append(current.pending, pendingEvent{
		event: event, sequence: sequence, arrival: time.Now(),
	})
	s.queued++
	signal(current)
	s.mu.Unlock()
	return nil
}

func signal(current *lane) {
	select {
	case current.notify <- struct{}{}:
	default:
	}
}

func pendingInArrivalOrder(pending []pendingEvent) []channel.Event {
	events := make([]channel.Event, 0, len(pending))
	for _, item := range pending {
		events = append(events, item.event)
	}
	return events
}

func (s *sequencer) run(current *lane) {
	for {
		s.mu.Lock()
		if len(current.ready) > 0 {
			event := current.ready[0]
			current.ready = current.ready[1:]
			s.mu.Unlock()
			s.process(event)
			s.mu.Lock()
			s.queued--
			s.mu.Unlock()
			continue
		}
		if len(current.pending) > 0 {
			deadline := current.pending[0].arrival.Add(s.window)
			wait := time.Until(deadline)
			if wait <= 0 {
				batch := current.pending
				current.pending = nil
				current.seen = nil
				s.mu.Unlock()
				sort.SliceStable(batch, func(i, j int) bool {
					return batch[i].sequence < batch[j].sequence
				})
				for _, item := range batch {
					s.mu.Lock()
					if item.sequence > current.maxSequence {
						current.maxSequence = item.sequence
					}
					s.mu.Unlock()
					s.process(item.event)
					s.mu.Lock()
					s.queued--
					s.mu.Unlock()
				}
				continue
			}
			s.mu.Unlock()
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-current.notify:
				timer.Stop()
			}
			continue
		}
		current.running = false
		if len(current.ready) == 0 && len(current.pending) == 0 {
			delete(s.lanes, current.key)
			s.mu.Unlock()
			return
		}
		s.mu.Unlock()
	}
}
