package media

import (
	"net/url"
	"regexp"
	"strings"
)

const maxPublicLinkLen = 1024

// textLinkPattern stops at whitespace, quotes, angle brackets, Chinese
// punctuation and non-ASCII text. WeChat share URLs are ASCII; allowing CJK
// characters would swallow the sentence that follows a pasted link.
var textLinkPattern = regexp.MustCompile(`(?i)https?://[A-Za-z0-9\-._~:/?#@!$&*+,;=%]+`)

// TextLinkURLs extracts public HTTP(S) links from a plain-text message. URLs
// that only serve WeChat's "upgrade the client" placeholder or a payment page
// are dropped, as are fragments: a shared article keeps its query parameters
// (WeChat's chksm is required) but never needs "#rd".
func TextLinkURLs(text string) []string {
	matches := textLinkPattern.FindAllString(text, -1)
	result := make([]string, 0, len(matches))
	seen := make(map[string]bool, len(matches))
	for _, match := range matches {
		cleaned := cleanPublicLink(match)
		if cleaned == "" || seen[cleaned] {
			continue
		}
		seen[cleaned] = true
		result = append(result, cleaned)
		if len(result) == 5 {
			break
		}
	}
	return result
}

// appLinkURL returns the readable web address of an appmsg card. Only card
// types whose <url> points at real content qualify: type 4 (video link),
// type 5 (link/article) and type 36 (merchant mini program). A type 33 mini
// program and type 51 Channels card carry placeholder or media URLs, and
// payment/red-packet/record cards must never be opened.
func appLinkURL(parsed appMsgXML) string {
	switch parsed.Type {
	case 4, 5, 36:
		if link := cleanPublicLink(parsed.URL); link != "" {
			return link
		}
		return cleanPublicLink(parsed.LowURL)
	default:
		return ""
	}
}

func cleanPublicLink(raw string) string {
	raw = stripCDATA(strings.TrimSpace(raw))
	raw = strings.ReplaceAll(raw, "&amp;", "&")
	// Sentence punctuation often touches the URL in Chinese text. None of
	// these characters can meaningfully end a share link.
	raw = strings.TrimRight(raw, ".,;:!?'\"")
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxPublicLinkLen {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.Host == "" || parsed.User != nil {
		return ""
	}
	parsed.Fragment = ""
	if placeholderLink(parsed) {
		return ""
	}
	for _, character := range parsed.String() {
		if character < 0x20 || character == 0x7f {
			return ""
		}
	}
	return parsed.String()
}

// placeholderLink recognises the dead links WeChat writes into unsupported
// cards. They all look like real URLs, but fetching them returns an upgrade
// notice or a payment entry point, never the content the user shared.
func placeholderLink(parsed *url.URL) bool {
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "support.weixin.qq.com", "wxapp.tc.qq.com", "wxapp.tenpay.com":
		return true
	}
	if host == "mp.weixin.qq.com" {
		return strings.HasPrefix(strings.ToLower(parsed.Path), "/mp/waerrpage")
	}
	return false
}
