package desktop

import (
	"net/url"
	"strings"
)

// redactURL removes query and fragment values so a tokenised bootstrap/setup
// URL can be written to logs. The full URL is still used for the browser.
func redactURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "<redacted-url>"
	}
	parsed.RawQuery = ""
	parsed.Fragment = ""
	if parsed.Path == "" {
		parsed.Path = "/"
	}
	return parsed.String()
}

// redactedError replaces known secret-bearing strings (for example the full
// tokenised URL returned by an opener) before the error is logged.
func redactedError(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		text = strings.ReplaceAll(text, secret, redactURL(secret))
	}
	return text
}
