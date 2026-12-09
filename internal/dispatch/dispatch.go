// Package dispatch implements the host-side wake and trigger rules. It is pure:
// it never reads the database, sends messages or talks to extensions. Keeping
// these rules in one place makes the sentence-initial AT, quote and owner
// boundaries testable without a live adapter.
package dispatch

import (
	"strings"
	"unicode"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// Mode is how a conversation decides whether a message enters dispatch.
type Mode string

const (
	// ModeAddressed requires a wake condition. Groups default to this.
	ModeAddressed Mode = "addressed"
	// ModeOwner only wakes messages from the channel owner. Private chats
	// default to this so strangers cannot invoke plugins by messaging the bot.
	ModeOwner Mode = "owner"
	// ModeAmbient processes every message. It is opt-in per channel or
	// conversation for trusted contacts.
	ModeAmbient Mode = "ambient"
)

// WakeReason explains why a message entered dispatch.
type WakeReason string

const (
	WakeNone    WakeReason = ""
	WakeMention WakeReason = "mention"
	WakeQuote   WakeReason = "quote"
	WakeOwner   WakeReason = "owner"
	WakeAmbient WakeReason = "ambient"
)

// Input is one inbound message's wake-relevant fields. BotID must already be
// channel-scoped, matching Mentions[].ID and Quote.Sender.ID.
type Input struct {
	Body     string
	Mentions []channel.Actor
	Quote    *channel.Quote
	BotID    string
	Owner    bool
	Mode     Mode
}

// Result is the view the host gives to observers and trigger plugins.
type Result struct {
	Awake    bool
	Body     string
	Mentions []channel.Actor
	Reason   WakeReason
}

// Evaluate applies the wake rules. In addressed mode, the three wake conditions
// are sentence-initial bot mention, quoting the bot, and owner. Owner mode wakes
// only the owner: private chats use it so a stranger's @ or quote cannot invoke
// a plugin. Ambient mode wakes every message and is opt-in; a message whose
// body starts with the bot mention is still reported as a mention wake, with
// the @ token stripped as usual, while every other ambient message reports an
// ambient wake. When the sentence-initial mention is the bot, exactly that
// mention and its @ token are removed; later bot mentions stay as parameters.
func Evaluate(input Input) Result {
	result := Result{
		Body:     input.Body,
		Mentions: append([]channel.Actor(nil), input.Mentions...),
	}
	_, body, mentions, ok := leadingBotMention(input.Body, input.Mentions, input.BotID)
	if input.Mode == ModeAmbient {
		result.Awake = true
		result.Reason = WakeAmbient
		if ok {
			result.Reason = WakeMention
			result.Body = body
			result.Mentions = mentions
		}
		return result
	}
	if input.Mode == ModeOwner {
		if input.Owner {
			result.Awake = true
			result.Reason = WakeOwner
			if ok {
				result.Body = body
				result.Mentions = mentions
			}
		}
		return result
	}
	if ok {
		result.Awake = true
		result.Reason = WakeMention
		result.Body = body
		result.Mentions = mentions
		return result
	}
	if quotedBot(input.Quote, input.BotID) {
		result.Awake = true
		result.Reason = WakeQuote
		return result
	}
	if input.Owner {
		result.Awake = true
		result.Reason = WakeOwner
	}
	return result
}

// leadingBotMention reports whether the body's first non-space token is an @
// token and Mentions[0] is the bot. It returns the body and mentions with that
// one token/mention removed.
func leadingBotMention(body string, mentions []channel.Actor, botID string) (bool, string, []channel.Actor, bool) {
	if botID == "" || len(mentions) == 0 || mentions[0].ID != botID {
		return false, body, mentions, false
	}
	trimmed := strings.TrimLeftFunc(body, unicode.IsSpace)
	if !strings.HasPrefix(trimmed, "@") {
		return false, body, mentions, false
	}
	end := strings.IndexFunc(trimmed, unicode.IsSpace)
	if end < 0 {
		end = len(trimmed)
	}
	stripped := strings.TrimLeftFunc(trimmed[end:], unicode.IsSpace)
	remaining := append([]channel.Actor(nil), mentions[1:]...)
	return true, stripped, remaining, true
}

func quotedBot(quote *channel.Quote, botID string) bool {
	return quote != nil && botID != "" && quote.Sender.ID == botID
}

// ValidTrigger reports whether a plugin may register trigger. A trigger is one
// non-space token, globally unique by convention, and may not shadow the host's
// /bot command.
func ValidTrigger(trigger string) bool {
	trigger = strings.TrimSpace(trigger)
	if trigger == "" || trigger == "bot" || trigger == "/bot" {
		return false
	}
	return !strings.ContainsFunc(trigger, unicode.IsSpace)
}

// MatchTrigger splits a dispatch-view body at its first token. The token must
// match trigger exactly; args is the remainder without leading whitespace.
func MatchTrigger(body, trigger string) (args string, ok bool) {
	body = strings.TrimLeftFunc(body, unicode.IsSpace)
	if body == "" || trigger == "" {
		return "", false
	}
	end := strings.IndexFunc(body, unicode.IsSpace)
	if end < 0 {
		end = len(body)
	}
	if body[:end] != trigger {
		return "", false
	}
	return strings.TrimLeftFunc(body[end:], unicode.IsSpace), true
}

// BotCommandBody reports whether body starts with the host's /bot token and
// returns the remainder after it. Only the exact token counts; "/botfoo" is an
// ordinary message.
func BotCommandBody(body string) (string, bool) {
	body = strings.TrimLeftFunc(body, unicode.IsSpace)
	if body == "/bot" {
		return "", true
	}
	if !strings.HasPrefix(body, "/bot ") && !strings.HasPrefix(body, "/bot\t") {
		return "", false
	}
	return strings.TrimLeftFunc(body[len("/bot"):], unicode.IsSpace), true
}

// ScopeBotID turns the adapter's native bot id into the host's channel-scoped
// identity. Wait and quote comparisons use this form.
func ScopeBotID(id channel.ChannelID, botID string) string {
	botID = strings.TrimSpace(botID)
	if botID == "" || id == "" {
		return ""
	}
	prefix := string(id) + "/"
	if strings.HasPrefix(botID, prefix) {
		return botID
	}
	return prefix + botID
}
