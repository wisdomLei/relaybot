// Package channelstatus keeps the last account state each adapter reported.
// The host uses it to fail sends fast when a channel is logged out or offline,
// and to expose per-channel health in the console without polling every
// adapter on every request.
package channelstatus

import (
	"sort"
	"sync"
	"time"

	"relaybot/channel"
)

// Status is one channel's last reported account state.
type Status struct {
	ChannelID channel.ChannelID    `json:"channelId"`
	Account   channel.Account      `json:"account"`
	State     channel.AccountState `json:"state"`
	Reason    string               `json:"reason,omitempty"`
	Since     time.Time            `json:"since"`
	UpdatedAt time.Time            `json:"updatedAt"`
}

// Registry is safe for concurrent use by event ingestion and HTTP handlers.
type Registry struct {
	mu       sync.RWMutex
	statuses map[channel.ChannelID]Status
	now      func() time.Time
}

func New() *Registry {
	return &Registry{statuses: make(map[channel.ChannelID]Status), now: time.Now}
}

// Set records the latest state for a channel. Missing Since is filled with the
// observation time, so a consumer always has a usable timestamp.
func (r *Registry) Set(id channel.ChannelID, status channel.AccountStatus) {
	if r == nil || id == "" {
		return
	}
	now := r.now()
	sinceWasZero := status.Since.IsZero()
	if sinceWasZero {
		status.Since = now
	}
	r.mu.Lock()
	if previous, ok := r.statuses[id]; ok && previous.State == status.State && sinceWasZero {
		// Repeated polls of an unchanged state must not move "since" forward;
		// only a state transition starts a new interval.
		status.Since = previous.Since
	}
	r.statuses[id] = Status{
		ChannelID: id,
		Account:   status.Account,
		State:     status.State,
		Reason:    status.Reason,
		Since:     status.Since,
		UpdatedAt: now,
	}
	r.mu.Unlock()
}

// Forget drops a channel's state after it disappears from the hub. Keeping the
// last online value would make the console report a channel that no longer
// exists, and the next session will report its own state anyway.
func (r *Registry) Forget(id channel.ChannelID) {
	if r == nil || id == "" {
		return
	}
	r.mu.Lock()
	delete(r.statuses, id)
	r.mu.Unlock()
}

// Get returns the last status for a channel and whether one was reported.
func (r *Registry) Get(id channel.ChannelID) (Status, bool) {
	if r == nil {
		return Status{}, false
	}
	r.mu.RLock()
	status, ok := r.statuses[id]
	r.mu.RUnlock()
	return status, ok
}

// Unavailable reports why a channel should not receive sends. An unknown
// channel is allowed: before the first status event the adapter may still be
// processing its login flow, and the send itself is the authoritative failure.
func (r *Registry) Unavailable(id channel.ChannelID) (string, bool) {
	status, ok := r.Get(id)
	if !ok || status.State == "" || status.State == channel.AccountOnline {
		return "", false
	}
	reason := status.Reason
	if reason == "" {
		reason = string(status.State)
	}
	return reason, true
}

// Snapshot returns every reported channel in stable ChannelID order.
func (r *Registry) Snapshot() []Status {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	if len(r.statuses) == 0 {
		r.mu.RUnlock()
		return nil
	}
	result := make([]Status, 0, len(r.statuses))
	for _, status := range r.statuses {
		result = append(result, status)
	}
	r.mu.RUnlock()
	sort.Slice(result, func(i, j int) bool { return result[i].ChannelID < result[j].ChannelID })
	return result
}
