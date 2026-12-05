package dispatch

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Registration is what a plugin session contributes to the host's dispatch
// table. A plugin may observe any declared event, trigger, or both.
type Registration struct {
	PluginID string
	Trigger  string
	Events   []string
}

// Table is the host-side trigger and observer registry. Trigger uniqueness is
// enforced here, not in individual plugins. Observer subscriptions are keyed by
// event type, so a plugin that only wants message.created never receives a
// recall notification.
type Table struct {
	mu        sync.RWMutex
	triggers  map[string]string          // trigger -> plugin id
	observers map[string]map[string]bool // event type -> plugin id -> subscribed
}

func NewTable() *Table {
	return &Table{
		triggers:  make(map[string]string),
		observers: make(map[string]map[string]bool),
	}
}

// Register replaces the plugin's previous registration. A trigger already held
// by another plugin is rejected, so two plugins can never squat the same word.
func (t *Table) Register(reg Registration) error {
	if t == nil {
		return errors.New("dispatch: table is not initialized")
	}
	pluginID := strings.TrimSpace(reg.PluginID)
	if pluginID == "" {
		return errors.New("dispatch: plugin id is empty")
	}
	trigger := strings.TrimSpace(reg.Trigger)
	if trigger != "" && !ValidTrigger(trigger) {
		return fmt.Errorf("dispatch: invalid trigger %q", trigger)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if trigger != "" {
		if owner, exists := t.triggers[trigger]; exists && owner != pluginID {
			return fmt.Errorf("dispatch: trigger %q is already registered by %q", trigger, owner)
		}
	}
	for existing, owner := range t.triggers {
		if owner == pluginID {
			delete(t.triggers, existing)
		}
	}
	if trigger != "" {
		t.triggers[trigger] = pluginID
	}
	for event, observers := range t.observers {
		delete(observers, pluginID)
		if len(observers) == 0 {
			delete(t.observers, event)
		}
	}
	for _, event := range reg.Events {
		event = strings.TrimSpace(event)
		if event == "" {
			continue
		}
		if t.observers[event] == nil {
			t.observers[event] = make(map[string]bool)
		}
		t.observers[event][pluginID] = true
	}
	return nil
}

// Conflict reports whether trigger is already owned by another plugin. The
// registration path calls it before accepting a plugin session so a duplicate
// trigger is rejected with a clear protocol error instead of being registered
// and then failing silently.
func (t *Table) Conflict(trigger, pluginID string) error {
	if t == nil {
		return nil
	}
	trigger = strings.TrimSpace(trigger)
	if trigger == "" || !ValidTrigger(trigger) {
		return fmt.Errorf("dispatch: invalid trigger %q", trigger)
	}
	t.mu.RLock()
	owner, exists := t.triggers[trigger]
	t.mu.RUnlock()
	if exists && owner != strings.TrimSpace(pluginID) {
		return fmt.Errorf("dispatch: trigger %q is already registered by %q", trigger, owner)
	}
	return nil
}

// Unregister removes a plugin's trigger and every observer subscription.
func (t *Table) Unregister(pluginID string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	for trigger, owner := range t.triggers {
		if owner == pluginID {
			delete(t.triggers, trigger)
		}
	}
	for event, observers := range t.observers {
		delete(observers, pluginID)
		if len(observers) == 0 {
			delete(t.observers, event)
		}
	}
	t.mu.Unlock()
}

// Match returns the plugin that owns trigger and the args after it.
func (t *Table) Match(body string) (pluginID, args string, ok bool) {
	if t == nil {
		return "", "", false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	for trigger, owner := range t.triggers {
		if arguments, matched := MatchTrigger(body, trigger); matched {
			return owner, arguments, true
		}
	}
	return "", "", false
}

// Observers returns the plugins subscribed to one event type in stable order.
func (t *Table) Observers(event string) []string {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	result := make([]string, 0, len(t.observers[event]))
	for pluginID := range t.observers[event] {
		result = append(result, pluginID)
	}
	t.mu.RUnlock()
	sort.Strings(result)
	return result
}

// Triggers returns a copy of trigger -> plugin id, used by /bot plugins and
// diagnostics.
func (t *Table) Triggers() map[string]string {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	result := make(map[string]string, len(t.triggers))
	for trigger, pluginID := range t.triggers {
		result[trigger] = pluginID
	}
	t.mu.RUnlock()
	return result
}
