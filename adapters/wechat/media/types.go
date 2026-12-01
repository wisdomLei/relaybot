// Package media parses WeChat media metadata out of the raw message JSON that
// Golem Core passes through, and downloads images from WeChat CDN URLs.
//
// The raw payload is intentionally treated as untrusted data: the former
// message in a quote can contain arbitrary XML, and its URL is fetched by the
// host. Fetch therefore refuses private, loopback and link-local destinations.
package media

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ErrNoQuote means the message does not contain a quoted message.
var ErrNoQuote = errors.New("message does not contain a quote")

// ErrNoImage means the quoted message is not an image or has no usable media.
var ErrNoImage = errors.New("quoted message does not contain a downloadable image")

// Image is the image metadata recovered from a message or quote.
type Image struct {
	URL      string
	ThumbURL string
	// FileID is WeChat's CDN file id. WeChat 4.x no longer puts an HTTP URL in
	// the image XML; cdn*url attributes carry this opaque token instead.
	FileID string
	Key    string
	// ThumbFileID and ThumbKey are the thumbnail's own CDN pair. A merged
	// record item usually carries both the full image and a thumbnail; the
	// thumbnail is the fallback when the full image has expired or cannot be
	// decrypted.
	ThumbFileID string
	ThumbKey    string
	MD5         string
	Size        uint64
	Width       int
	Height      int
	ID          uint64
	NewID       uint64
	Sender      string
}

// Quote is the quoted part of a message.
type Quote struct {
	SenderID   string
	SenderName string
	Kind       Kind
	AppType    int
	Body       string // readable quoted body, without the "[引用 ...]" wrapper
	// LinkURL is the public address of a quoted link card, kept beside Body for
	// the same reason as Description.LinkURL.
	LinkURL string
	// Type and Text are the legacy fields kept for callers that already used
	// them. Type normally mirrors Kind ("image", "voice", ...); an app image
	// keeps the legacy "image" marker even though Kind stays KindApp.
	Type       string
	Text       string
	Image      *Image
	Voice      *VoiceMeta
	Record     *Record
	ContentXML string
	// ID and NewID are the quoted message's Core identities (refermsg svrid /
	// newid). They let the engine look up the original row and recover a merged
	// record's full item list, which WeChat omits from the refermsg copy.
	ID    uint64
	NewID uint64
}

// ParseQuote extracts the quoted message from a raw Core message payload.
func ParseQuote(raw []byte) (*Quote, error) {
	value, _ := decodeAny(raw)
	content := findContent(value)
	if strings.TrimSpace(content) == "" {
		content = strings.TrimSpace(string(raw))
	}
	content = stripSenderPrefix(content)
	if quote := parseQuoteXML(content); quote != nil {
		return quote, nil
	}
	if quote := parseQuoteJSON(value); quote != nil {
		return quote, nil
	}
	return nil, ErrNoQuote
}

// ParseCurrentImage extracts an image from the current message payload.
func ParseCurrentImage(raw []byte) (*Image, error) {
	value, _ := decodeAny(raw)
	content := findContent(value)
	if strings.TrimSpace(content) == "" {
		content = strings.TrimSpace(string(raw))
	}
	content = stripSenderPrefix(content)
	if image := extractImage(content); image != nil {
		return image, nil
	}
	if image := imageFromMap(value); image != nil {
		return image, nil
	}
	return nil, ErrNoImage
}

func decodeAny(raw []byte) (any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, errors.New("empty raw message")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return value, nil
}

func findContent(value any) string {
	switch typed := value.(type) {
	case string:
		trimmed := strings.TrimSpace(typed)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			if nested, err := decodeAny([]byte(trimmed)); err == nil {
				if content := findContent(nested); content != "" {
					return content
				}
			}
		}
		return typed
	case map[string]any:
		for _, key := range []string{"content", "push_content"} {
			if content := textOf(typed[key]); strings.TrimSpace(content) != "" {
				return content
			}
		}
		for _, key := range []string{"data", "message", "result", "new_message", "newMessage"} {
			if nested, exists := typed[key]; exists {
				if content := findContent(nested); content != "" {
					return content
				}
			}
		}
	case []any:
		for _, item := range typed {
			if content := findContent(item); content != "" {
				return content
			}
		}
	}
	return ""
}

func textOf(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		for _, key := range []string{"value", "text", "content"} {
			if text, ok := typed[key].(string); ok {
				return text
			}
		}
	}
	return ""
}

var quoteTags = []string{"refermsg", "quote", "quoted", "refer", "reference"}

type quoteXML struct {
	Type        string     `xml:"type"`
	ServerID    uint64     `xml:"svrid"`
	NewID       uint64     `xml:"newid"`
	FromUser    string     `xml:"fromusr"`
	ChatUser    string     `xml:"chatusr"`
	DisplayName string     `xml:"displayname"`
	CreateTime  uint64     `xml:"createtime"`
	Content     contentXML `xml:"content"`
}

type contentXML struct {
	Inner string `xml:",innerxml"`
	Text  string `xml:",chardata"`
}

func parseQuoteXML(content string) *Quote {
	content = normalizeEmbeddedXML(content)
	for _, tag := range quoteTags {
		element := findElement(content, tag)
		if element == "" {
			continue
		}
		var parsed quoteXML
		if err := xml.Unmarshal([]byte(element), &parsed); err != nil {
			continue
		}
		body := parsed.Content.Text
		if strings.TrimSpace(body) == "" {
			body = stripCDATA(parsed.Content.Inner)
		}
		body = normalizeEmbeddedXML(body)
		description := describeQuoted(parsed.Type, body)
		quote := &Quote{
			SenderID:   firstNonEmpty(parsed.ChatUser, parsed.FromUser),
			SenderName: parsed.DisplayName,
			Kind:       description.Kind,
			AppType:    description.AppType,
			Body:       scrubRawFragments(description.Body),
			LinkURL:    description.LinkURL,
			Type:       normalizeType(parsed.Type),
			Text:       body,
			Image:      description.Image,
			Voice:      description.Voice,
			Record:     description.Record,
			ContentXML: body,
			ID:         parsed.ServerID,
			NewID:      parsed.NewID,
		}
		if quote.Type == "" {
			quote.Type = string(description.Kind)
		}
		if quote.Voice != nil {
			quote.Voice.ID = parsed.ServerID
			quote.Voice.NewID = parsed.NewID
		}
		if quote.Image != nil {
			quote.Image.ID = parsed.ServerID
			quote.Image.NewID = parsed.NewID
			quote.Image.Sender = firstNonEmpty(parsed.ChatUser, parsed.FromUser)
			// Preserve the legacy marker used by older callers.
			quote.Type = "image"
		}
		return quote
	}
	return nil
}

func parseQuoteJSON(value any) *Quote {
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range quoteTags {
			raw, exists := typed[key]
			if !exists {
				continue
			}
			if nested, ok := raw.(map[string]any); ok {
				content := normalizeEmbeddedXML(firstNonEmpty(textOf(nested["content"]), textOf(nested["text"])))
				description := describeQuoted(textOf(nested["type"]), content)
				quote := &Quote{
					SenderID:   firstNonEmpty(textOf(nested["sender"]), textOf(nested["username"]), textOf(nested["from"])),
					SenderName: firstNonEmpty(textOf(nested["displayname"]), textOf(nested["sender_name"])),
					Kind:       description.Kind,
					AppType:    description.AppType,
					Body:       scrubRawFragments(description.Body),
					LinkURL:    description.LinkURL,
					Type:       normalizeType(textOf(nested["type"])),
					Text:       content,
					Image:      description.Image,
					Voice:      description.Voice,
					Record:     description.Record,
					ContentXML: content,
					ID:         uintFromAny(nested["svrid"]),
					NewID:      uintFromAny(nested["newid"]),
				}
				if quote.Type == "" {
					quote.Type = string(description.Kind)
				}
				if quote.Image != nil {
					quote.Type = "image"
				}
				return quote
			}
			if text, ok := raw.(string); ok {
				if quote := parseQuoteXML(text); quote != nil {
					return quote
				}
				description := describeQuoted("", text)
				return &Quote{
					Kind:       description.Kind,
					Body:       scrubRawFragments(description.Body),
					LinkURL:    description.LinkURL,
					Type:       string(description.Kind),
					Text:       text,
					ContentXML: text,
				}
			}
		}
		for _, key := range []string{"data", "message", "result"} {
			if nested, exists := typed[key]; exists {
				if quote := parseQuoteJSON(nested); quote != nil {
					return quote
				}
			}
		}
	case []any:
		for _, item := range typed {
			if quote := parseQuoteJSON(item); quote != nil {
				return quote
			}
		}
	case string:
		if quote := parseQuoteXML(typed); quote != nil {
			return quote
		}
	}
	return nil
}

func imageFromMap(value any) *Image {
	typed, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	image := &Image{
		URL:         firstNonEmpty(httpImageURL(textOf(typed["cdnbigimgurl"])), httpImageURL(textOf(typed["url"])), httpImageURL(textOf(typed["cdnmidimgurl"]))),
		ThumbURL:    httpImageURL(textOf(typed["cdnthumburl"])),
		FileID:      firstNonEmpty(cdnFileID(textOf(typed["cdnbigimgurl"])), cdnFileID(textOf(typed["cdnmidimgurl"]))),
		Key:         firstNonEmpty(textOf(typed["aeskey"]), textOf(typed["cdnbigimgaeskey"])),
		ThumbFileID: cdnFileID(textOf(typed["cdnthumburl"])),
		ThumbKey:    textOf(typed["cdnthumbaeskey"]),
		MD5:         firstNonEmpty(textOf(typed["md5"]), textOf(typed["cdnbigimgmd5"])),
		Size:        firstUint(typed["length"], typed["cdnbigimgsize"], typed["size"]),
		Width:       int(firstUint(typed["cdnbigimgwidth"], typed["width"])),
		Height:      int(firstUint(typed["cdnbigimgheight"], typed["height"])),
	}
	if image.FileID == "" && image.ThumbFileID != "" {
		image.FileID = image.ThumbFileID
		if image.ThumbKey != "" {
			image.Key = image.ThumbKey
		}
	}
	if image.URL == "" && image.ThumbURL == "" && image.FileID == "" {
		return nil
	}
	return image
}

type xmlImage struct {
	URL         string `xml:"cdnbigimgurl,attr"`
	MidURL      string `xml:"cdnmidimgurl,attr"`
	ThumbURL    string `xml:"cdnthumburl,attr"`
	Key         string `xml:"aeskey,attr"`
	MidKey      string `xml:"cdnmidimgaeskey,attr"`
	ThumbKey    string `xml:"cdnthumbaeskey,attr"`
	MD5         string `xml:"cdnbigimgmd5,attr"`
	MidMD5      string `xml:"cdnmidimgmd5,attr"`
	ThumbMD5    string `xml:"cdnthumbmd5,attr"`
	Length      uint64 `xml:"length,attr"`
	BigSize     uint64 `xml:"cdnbigimgsize,attr"`
	ThumbLength uint64 `xml:"cdnthumblength,attr"`
	Width       int    `xml:"cdnbigimgwidth,attr"`
	Height      int    `xml:"cdnbigimgheight,attr"`
	ThumbWidth  int    `xml:"cdnthumbwidth,attr"`
	ThumbHeight int    `xml:"cdnthumbheight,attr"`
}

func extractImage(content string) *Image {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	decoder := xml.NewDecoder(strings.NewReader(content))
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		start, ok := token.(xml.StartElement)
		if !ok || !strings.EqualFold(start.Name.Local, "img") {
			continue
		}
		var parsed xmlImage
		if err := decoder.DecodeElement(&parsed, &start); err != nil {
			continue
		}
		image := &Image{
			URL:         firstNonEmpty(httpImageURL(parsed.URL), httpImageURL(parsed.MidURL), httpImageURL(parsed.ThumbURL)),
			ThumbURL:    httpImageURL(parsed.ThumbURL),
			FileID:      firstNonEmpty(cdnFileID(parsed.URL), cdnFileID(parsed.MidURL)),
			Key:         firstNonEmpty(parsed.Key, parsed.MidKey),
			ThumbFileID: cdnFileID(parsed.ThumbURL),
			ThumbKey:    parsed.ThumbKey,
			MD5:         firstNonEmpty(parsed.MD5, parsed.MidMD5, parsed.ThumbMD5),
			Size:        firstNonZero(parsed.BigSize, parsed.Length, parsed.ThumbLength),
			Width:       firstNonZeroInt(parsed.Width, parsed.ThumbWidth),
			Height:      firstNonZeroInt(parsed.Height, parsed.ThumbHeight),
		}
		if image.FileID == "" && image.ThumbFileID != "" {
			image.FileID = image.ThumbFileID
			if image.ThumbKey != "" {
				image.Key = image.ThumbKey
			}
		}
		if image.URL != "" || image.FileID != "" {
			return image
		}
	}
	// Some Core versions hand us the image attributes without a surrounding
	// element, or with XML that is not well formed. Keep a tight fallback that
	// only accepts explicit CDN attribute names.
	return imageFromAttributes(content)
}

func imageFromAttributes(content string) *Image {
	lower := strings.ToLower(content)
	if !strings.Contains(lower, "cdnbigimgurl") && !strings.Contains(lower, "cdnmidimgurl") && !strings.Contains(lower, "cdnthumburl") {
		return nil
	}
	bigURL := attribute(content, "cdnbigimgurl")
	midURL := attribute(content, "cdnmidimgurl")
	thumbURL := attribute(content, "cdnthumburl")
	image := &Image{
		URL:         firstNonEmpty(httpImageURL(bigURL), httpImageURL(midURL), httpImageURL(thumbURL)),
		ThumbURL:    httpImageURL(thumbURL),
		FileID:      firstNonEmpty(cdnFileID(bigURL), cdnFileID(midURL)),
		Key:         firstNonEmpty(attribute(content, "aeskey"), attribute(content, "cdnbigimgaeskey")),
		ThumbFileID: cdnFileID(thumbURL),
		ThumbKey:    firstNonEmpty(attribute(content, "cdnthumbaeskey"), attribute(content, "cdnthumbkey")),
		MD5:         firstNonEmpty(attribute(content, "cdnbigimgmd5"), attribute(content, "md5")),
	}
	if image.FileID == "" && image.ThumbFileID != "" {
		image.FileID = image.ThumbFileID
		if image.ThumbKey != "" {
			image.Key = image.ThumbKey
		}
	}
	image.Size = parseUint(attribute(content, "cdnbigimgsize"))
	if image.Size == 0 {
		image.Size = parseUint(attribute(content, "length"))
	}
	image.Width = int(parseUint(attribute(content, "cdnbigimgwidth")))
	image.Height = int(parseUint(attribute(content, "cdnbigimgheight")))
	if image.URL == "" && image.ThumbURL == "" && image.FileID == "" {
		return nil
	}
	return image
}

// httpImageURL returns value only when it is a real http(s) URL. WeChat 4.x
// puts an opaque CDN file id in cdn*url attributes, and passing that to an HTTP
// client would fail.
func httpImageURL(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	return value
}

// cdnFileID returns value when it looks like WeChat's opaque CDN file id
// rather than an HTTP URL.
func cdnFileID(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || httpImageURL(value) != "" {
		return ""
	}
	return value
}

func attribute(content, name string) string {
	lower := strings.ToLower(content)
	target := strings.ToLower(name)
	for offset := 0; offset < len(lower); {
		index := strings.Index(lower[offset:], target)
		if index < 0 {
			return ""
		}
		index += offset
		before := index == 0 || !isNameByte(lower[index-1])
		after := index + len(target)
		for after < len(lower) && (lower[after] == ' ' || lower[after] == '\t' || lower[after] == '\r' || lower[after] == '\n') {
			after++
		}
		if before && after < len(lower) && lower[after] == '=' {
			after++
			for after < len(lower) && (lower[after] == ' ' || lower[after] == '\t') {
				after++
			}
			if after >= len(lower) {
				return ""
			}
			quote := lower[after]
			if quote != '"' && quote != '\'' {
				return ""
			}
			end := strings.IndexByte(lower[after+1:], quote)
			if end < 0 {
				return ""
			}
			value := content[after+1 : after+1+end]
			decoded, err := url.QueryUnescape(value)
			if err == nil {
				value = decoded
			}
			return strings.ReplaceAll(strings.ReplaceAll(value, "&amp;", "&"), "&#38;", "&")
		}
		offset = index + len(target)
	}
	return ""
}

func isNameByte(value byte) bool {
	return value >= 'a' && value <= 'z' || value >= '0' && value <= '9' || value == '_' || value == '-' || value == ':'
}

func findElement(content, tag string) string {
	lower := strings.ToLower(content)
	open := "<" + strings.ToLower(tag)
	closeTag := "</" + strings.ToLower(tag) + ">"
	start := strings.Index(lower, open)
	if start < 0 {
		return ""
	}
	if start+len(open) < len(lower) {
		next := lower[start+len(open)]
		if next != '>' && next != ' ' && next != '\t' && next != '\r' && next != '\n' {
			return ""
		}
	}
	end := strings.Index(lower[start:], closeTag)
	if end < 0 {
		// Self-closing quote elements are not useful, but keep the fragment
		// when the payload is truncated so attribute extraction can still work.
		return content[start:]
	}
	end += start + len(closeTag)
	return content[start:end]
}

func stripCDATA(value string) string {
	value = strings.TrimSpace(value)
	for strings.HasPrefix(value, "<![CDATA[") && strings.HasSuffix(value, "]]>") {
		value = strings.TrimSpace(value[len("<![CDATA[") : len(value)-len("]]>")])
	}
	return value
}

func normalizeType(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "text":
		return "text"
	case "3", "image":
		return "image"
	case "34", "voice":
		return "voice"
	case "43", "video":
		return "video"
	case "47", "emoji":
		return "emoji"
	case "49", "app":
		return "app"
	case "6", "file":
		return "file"
	case "":
		return ""
	default:
		return strings.TrimSpace(value)
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func firstUint(values ...any) uint64 {
	for _, value := range values {
		if parsed := parseUint(textOf(value)); parsed != 0 {
			return parsed
		}
	}
	return 0
}

// uintFromAny reads a numeric field that may arrive as a JSON number or a
// string, as Core does for svrid/newid.
func uintFromAny(value any) uint64 {
	switch typed := value.(type) {
	case float64:
		if typed > 0 {
			return uint64(typed)
		}
	case string:
		return parseUint(typed)
	}
	return 0
}

func parseUint(value string) uint64 {
	parsed, _ := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
	return parsed
}

func firstNonZero(values ...uint64) uint64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

func firstNonZeroInt(values ...int) int {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

// ValidateURL checks that a URL is an absolute HTTP(S) URL.
func ValidateURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid media URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, errors.New("media URL must use http or https")
	}
	if parsed.Host == "" {
		return nil, errors.New("media URL is missing a host")
	}
	return parsed, nil
}
