package channelops

import (
	"strings"
	"sync"
)

// QuoteGate carries the inbound message that triggered a plugin command so the
// plugin's first plain text reply in that conversation quotes it. The engine
// arms the gate before the command call and clears it afterwards; a reply that
// does not arrive within that window stays a plain message.
type QuoteGate struct {
	mu      sync.Mutex
	pending map[string]Quote
}

func NewQuoteGate() *QuoteGate {
	return &QuoteGate{pending: make(map[string]Quote)}
}

func quoteKey(pluginID, target string) string {
	return strings.TrimSpace(pluginID) + "\x00" + strings.TrimSpace(target)
}

// Arm records the refer to use for the next reply of one plugin in one
// conversation.
func (g *QuoteGate) Arm(pluginID, target string, refer Quote) {
	if g == nil || strings.TrimSpace(pluginID) == "" || strings.TrimSpace(target) == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending == nil {
		g.pending = make(map[string]Quote)
	}
	g.pending[quoteKey(pluginID, target)] = refer
}

// Clear drops a pending refer, used when the triggering call has finished.
func (g *QuoteGate) Clear(pluginID, target string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.pending, quoteKey(pluginID, target))
}

// Take consumes one pending refer. Only the first text reply is quoted.
func (g *QuoteGate) Take(pluginID, target string) (Quote, bool) {
	if g == nil {
		return Quote{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	key := quoteKey(pluginID, target)
	refer, ok := g.pending[key]
	if ok {
		delete(g.pending, key)
	}
	return refer, ok
}
