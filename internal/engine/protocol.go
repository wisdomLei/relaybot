package engine

import (
	"encoding/json"
	"strings"
)

// protocolActions are the only values a plugin reply decision may carry. Any
// other action is somebody else's JSON and must not be interpreted as ours.
var protocolActions = map[string]bool{"reply": true, "silent": true}

// protocolKeys are the only fields our decision object may carry. An object
// with an extra key belongs to the chat, not to us.
var protocolKeys = map[string]bool{
	"action": true, "text": true, "mentions": true, "quote": true, "parts": true,
}

func isProtocolEnvelope(raw map[string]json.RawMessage) bool {
	encoded, ok := raw["action"]
	if !ok {
		return false
	}
	var action string
	if json.Unmarshal(encoded, &action) != nil {
		return false
	}
	if !protocolActions[strings.ToLower(strings.TrimSpace(action))] {
		return false
	}
	for key := range raw {
		if !protocolKeys[key] {
			return false
		}
	}
	return true
}

// stripProtocolEnvelope removes a decision JSON object leaked into reply text.
// Plugins are expected to parse the decision out; this keeps an older plugin
// from exposing the internal format to the chat.
//
// Only a trailing object with the exact protocol shape is removed, so a reply
// that intentionally contains JSON is preserved.
func stripProtocolEnvelope(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return trimmed
	}
	if strings.HasPrefix(trimmed, `"`) {
		var inner string
		if json.Unmarshal([]byte(trimmed), &inner) == nil {
			inner = strings.TrimSpace(inner)
			if strings.HasPrefix(inner, "{") {
				trimmed = inner
			}
		}
	}
	if strings.Contains(trimmed, `{\"action\"`) {
		trimmed = strings.TrimSpace(strings.ReplaceAll(trimmed, `\"`, `"`))
	}
	if !strings.Contains(trimmed, `"action"`) {
		return trimmed
	}
	if index := trailingFencedProtocolEnvelope(trimmed); index >= 0 {
		return strings.TrimSpace(trimmed[:index])
	}
	if index := trailingProtocolEnvelope(trimmed); index >= 0 {
		return strings.TrimSpace(trimmed[:index])
	}
	for _, marker := range []string{
		`{"action":"reply"`, `{"action":"silent"`,
		`{"action": "reply"`, `{"action": "silent"`,
	} {
		index := strings.LastIndex(trimmed, marker)
		if index < 0 || insideCodeFence(trimmed[:index]) {
			continue
		}
		if strings.Contains(trimmed[index+len(marker):], "}") {
			continue
		}
		return strings.TrimSpace(trimmed[:index])
	}
	return trimmed
}

func trailingProtocolEnvelope(text string) int {
	for index := strings.LastIndex(text, "{"); index >= 0; index = strings.LastIndex(text[:index], "{") {
		if insideCodeFence(text[:index]) {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(text[index:]))
		var raw map[string]json.RawMessage
		if decoder.Decode(&raw) != nil {
			continue
		}
		if !isProtocolEnvelope(raw) {
			continue
		}
		if strings.TrimSpace(text[index+int(decoder.InputOffset()):]) != "" {
			continue
		}
		return index
	}
	return -1
}

func insideCodeFence(prefix string) bool {
	return strings.Count(prefix, "```")%2 == 1
}

func trailingFencedProtocolEnvelope(text string) int {
	trimmed := strings.TrimRight(text, " \t\r\n")
	if !strings.HasSuffix(trimmed, "```") {
		return -1
	}
	start := strings.LastIndex(strings.TrimSuffix(trimmed, "```"), "```")
	if start < 0 {
		return -1
	}
	body := strings.TrimSpace(trimmed[start:])
	body = strings.TrimPrefix(body, "```")
	body = strings.TrimPrefix(body, "json")
	body = strings.TrimPrefix(body, "JSON")
	body = strings.TrimSuffix(strings.TrimSpace(body), "```")
	body = strings.TrimSpace(body)
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &raw) != nil || !isProtocolEnvelope(raw) {
		return -1
	}
	return start
}
