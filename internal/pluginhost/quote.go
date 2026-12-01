package pluginhost

import (
	"strconv"

	"relaybot/channel"
	"relaybot/internal/channelops"
)

// Quotes exposes the shared quote gate so capability handlers and local plugin
// processes use the same quoting behaviour.
func (s *Supervisor) Quotes() *channelops.QuoteGate {
	return s.quotes
}

// ArmQuote makes the next text reply of one plugin in one conversation quote
// the triggering message.
func (s *Supervisor) ArmQuote(pluginID, target string, message channel.Message) {
	quote := channelops.Quote{}
	if message.Quote != nil {
		quote.Sender = message.Quote.Sender.ID
		quote.Content = message.Quote.Text
	}
	if message.Ref.ID != "" {
		quote.NewID, _ = strconv.ParseUint(message.Ref.ID, 10, 64)
	}
	s.quotes.Arm(pluginID, target, quote)
}

// ClearQuote drops any still-pending quote for one plugin and conversation.
func (s *Supervisor) ClearQuote(pluginID, target string) {
	s.quotes.Clear(pluginID, target)
}
