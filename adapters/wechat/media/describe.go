package media

import (
	"encoding/xml"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// Kind is the normalized message kind exposed to the AI layer. It is separate
// from the legacy Quote.Type string so callers can switch on a small, stable
// value set instead of parsing WeChat's numeric types themselves.
type Kind string

const (
	KindText     Kind = "text"
	KindImage    Kind = "image"
	KindVoice    Kind = "voice"
	KindVideo    Kind = "video"
	KindEmoji    Kind = "emoji"
	KindLocation Kind = "location"
	KindFile     Kind = "file"
	KindApp      Kind = "app"
	KindSystem   Kind = "system"
	KindUnknown  Kind = "unknown"
)

// VoiceMeta is the metadata recovered from a <voicemsg> element. Length is the
// byte count of the encoded voice body (the size parameter of Core's
// transcribe API); DurationMS is voicelength in milliseconds.
type VoiceMeta struct {
	Length     uint64
	DurationMS uint64
	Format     int
	CancelFlag bool
	EndFlag    bool
	FromUser   string
	// ID and NewID identify the voice message for Core's transcribe/download
	// APIs. A current message leaves them zero (the engine fills them from the
	// incoming message); a quoted voice fills them from <refermsg>.
	ID    uint64
	NewID uint64
}

// Transcript is the result of transcribing one voice message.
type Transcript struct {
	Text   string
	Status string // "" normal; "empty"; "failed"; "cancelled"; "unfinished"
}

// Transcripts carries the transcripts for the current and quoted messages.
type Transcripts struct {
	Current Transcript
	Quoted  Transcript
}

// RecordItem is one entry of a merged chat record.
type RecordItem struct {
	Type   int    // datatype
	Text   string // datadesc
	Sender string // sourcename
	Time   string // sourcetime
	// Image is the CDN metadata of an image entry (datatype 2). It stays nil
	// when the record copy carries no download identifiers, which is common for
	// preview-only copies.
	Image *Image
	// nested holds a one-level-deep merged record embedded in this item.
	nested *Record
}

// Record is a merged chat record (appmsg subtype 19).
type Record struct {
	Title   string
	Desc    string
	Count   int
	HasData bool
	Items   []RecordItem
}

// Description is a readable view of a single incoming message.
type Description struct {
	Kind    Kind
	AppType int
	Body    string // readable body of the current message; voice uses a placeholder
	// LinkURL is the public web address of a shared link card. It stays out of
	// Body so ordinary chat context does not carry long URLs; the AI can read
	// it on demand with the article tool.
	LinkURL string
	Image   *Image
	Voice   *VoiceMeta
	Record  *Record // merged chat record (app subtype 19), available but not expanded
	Quote   *Quote
}

// Describe turns a raw Core message into a readable description. content.value
// is preferred over body; anything that cannot be parsed falls back to body.
// No raw XML is ever returned as text.
func Describe(messageType, body, rawJSON string) Description {
	description := describeMessage(messageType, body, rawJSON)
	description.Body = scrubRawFragments(description.Body)
	return description
}

// Render returns the final AI-facing text. The current body and the quoted
// message are separated by a newline; an empty body yields only the quote.
func (d Description) Render(transcripts Transcripts) string {
	body := strings.TrimSpace(d.Body)
	if d.Kind == KindVoice {
		body = renderCurrentVoice(d.Voice, transcripts.Current)
	}
	parts := make([]string, 0, 2)
	if body != "" {
		parts = append(parts, body)
	}
	if d.Quote != nil {
		if quoted := renderQuote(*d.Quote, transcripts.Quoted); quoted != "" {
			parts = append(parts, quoted)
		}
	}
	return scrubRawFragments(strings.Join(parts, "\n"))
}

// MediaOnly reports whether this message carries media the AI cannot read on
// its own and should only be handled when a text message quotes it.
func (d Description) MediaOnly() bool {
	switch d.Kind {
	case KindImage, KindVideo, KindFile:
		return true
	case KindApp:
		switch d.AppType {
		case 2, 6, 19:
			return true
		}
	}
	return false
}

// contentForDescription prefers content.value from rawJSON, strips the group
// sender prefix Core may add, and falls back to body when nothing usable is
// present.
func contentForDescription(rawJSON, body string) string {
	raw := strings.TrimSpace(rawJSON)
	if raw != "" {
		if value, err := decodeAny([]byte(raw)); err == nil {
			if content := findContent(value); strings.TrimSpace(content) != "" {
				content = stripSenderPrefix(content)
				if strings.TrimSpace(content) != "" {
					return content
				}
			}
		}
	}
	return body
}

func describeMessage(messageType, body, rawJSON string) Description {
	content := contentForDescription(rawJSON, body)
	rawType := strings.TrimSpace(messageType)
	lower := strings.ToLower(rawType)

	if number, err := strconv.Atoi(lower); err == nil {
		switch number {
		case 10000, 10002:
			return describeSystem(content, body)
		case 37:
			return Description{Kind: KindSystem, Body: "[好友申请]"}
		case 42:
			return describeNameCard(content, body)
		case 50:
			return Description{Kind: KindSystem, Body: "[通话]"}
		case 51:
			return Description{Kind: KindSystem, Body: ""}
		}
		if kind, ok := kindForNumber(number); ok {
			return describeKind(kind, content, body, rawJSON)
		}
		return Description{Kind: KindUnknown, Body: unknownPlaceholder(lower)}
	}

	switch lower {
	case "", "text":
		return describeKind(KindText, content, body, rawJSON)
	case "image":
		return describeKind(KindImage, content, body, rawJSON)
	case "voice":
		return describeKind(KindVoice, content, body, rawJSON)
	case "video":
		return describeKind(KindVideo, content, body, rawJSON)
	case "emoji":
		return describeKind(KindEmoji, content, body, rawJSON)
	case "location":
		return describeKind(KindLocation, content, body, rawJSON)
	case "file":
		return describeKind(KindFile, content, body, rawJSON)
	case "app":
		return describeKind(KindApp, content, body, rawJSON)
	case "system":
		return describeSystem(content, body)
	case "unknown":
		return Description{Kind: KindUnknown, Body: unknownPlaceholder(rawType)}
	}
	return Description{Kind: KindUnknown, Body: unknownPlaceholder(rawType)}
}

func kindForNumber(number int) (Kind, bool) {
	switch number {
	case 1:
		return KindText, true
	case 3:
		return KindImage, true
	case 34:
		return KindVoice, true
	case 43:
		return KindVideo, true
	case 47:
		return KindEmoji, true
	case 48:
		return KindLocation, true
	case 49:
		return KindApp, true
	case 6:
		return KindFile, true
	}
	return KindUnknown, false
}

func describeKind(kind Kind, content, body, rawJSON string) Description {
	content = normalizeEmbeddedXML(content)
	switch kind {
	case KindText:
		text := plainTextContent(content)
		if text == "" {
			text = plainTextContent(body)
		}
		return Description{Kind: KindText, Body: text}
	case KindImage:
		image := extractImage(content)
		if image == nil && body != content {
			image = extractImage(body)
		}
		if image == nil && strings.TrimSpace(rawJSON) != "" {
			if parsed, err := ParseCurrentImage([]byte(rawJSON)); err == nil {
				image = parsed
			}
		}
		return Description{Kind: KindImage, Body: "[图片]", Image: image}
	case KindVoice:
		voice := parseVoiceMessage(content)
		if voice == nil && body != content {
			voice = parseVoiceMessage(body)
		}
		return Description{Kind: KindVoice, Body: voicePlaceholder(voice), Voice: voice}
	case KindVideo:
		return Description{Kind: KindVideo, Body: videoPlaceholder(content)}
	case KindEmoji:
		return Description{Kind: KindEmoji, Body: "[表情]"}
	case KindLocation:
		return Description{Kind: KindLocation, Body: locationPlaceholder(content)}
	case KindFile:
		if description := describeFile(content, body); description.Body != "" {
			return description
		}
		return Description{Kind: KindFile, Body: "[文件]"}
	case KindApp:
		return describeApp(content, body)
	case KindSystem:
		return describeSystem(content, body)
	default:
		return Description{Kind: KindUnknown, Body: unknownPlaceholder(string(kind))}
	}
}

// describeQuoted renders the content of a <refermsg> according to its quoted
// type. It is shared by ParseQuote and type 57 app messages.
func describeQuoted(quotedType, content string) Description {
	content = normalizeEmbeddedXML(content)
	rawType := strings.TrimSpace(quotedType)
	kind := KindUnknown

	if number, err := strconv.Atoi(rawType); err == nil {
		switch number {
		case 10000, 10002:
			return describeSystem(content, "")
		case 37:
			return Description{Kind: KindSystem, Body: "[好友申请]"}
		case 42:
			return describeNameCard(content, "")
		case 50:
			return Description{Kind: KindSystem, Body: "[通话]"}
		case 51:
			return Description{Kind: KindSystem, Body: ""}
		}
		if known, ok := kindForNumber(number); ok {
			kind = known
		}
	} else {
		switch strings.ToLower(rawType) {
		case "text":
			kind = KindText
		case "image":
			kind = KindImage
		case "voice":
			kind = KindVoice
		case "video":
			kind = KindVideo
		case "emoji":
			kind = KindEmoji
		case "location":
			kind = KindLocation
		case "file":
			kind = KindFile
		case "app":
			kind = KindApp
		case "system":
			return describeSystem(content, "")
		}
	}
	if kind == KindUnknown {
		kind = inferKindFromContent(content)
	}
	// A quoted merged record can arrive as a bare <recordinfo>/<recorditem>
	// fragment rather than a complete <appmsg>.
	if kind == KindApp && appMsgElement(content) == "" {
		if record := recordFromContent(content); record != nil {
			return Description{Kind: KindApp, AppType: 19, Body: recordHeader(record), Record: record}
		}
	}
	description := describeKind(kind, content, "", "")
	if description.Kind == KindApp && description.AppType == 19 {
		// WeChat's refermsg copy of a type 19 record usually keeps only the
		// title and a <des> preview; the recorditem is empty. Synthesize a
		// preview-only Record so the quote renders below the header.
		if parsed, ok := parseAppMsg(content); ok {
			if description.Record == nil {
				description.Record = &Record{Title: strings.TrimSpace(parsed.Title), Desc: strings.TrimSpace(parsed.Des)}
			} else if !description.Record.HasData {
				if strings.TrimSpace(description.Record.Title) == "" {
					description.Record.Title = strings.TrimSpace(parsed.Title)
				}
				if strings.TrimSpace(description.Record.Desc) == "" {
					description.Record.Desc = strings.TrimSpace(parsed.Des)
				}
			}
			description.Body = recordHeader(description.Record)
		}
	}
	return description
}

func inferKindFromContent(content string) Kind {
	lower := strings.ToLower(content)
	switch {
	case strings.Contains(lower, "<voicemsg"):
		return KindVoice
	case strings.Contains(lower, "<videomsg"):
		return KindVideo
	case strings.Contains(lower, "<location"):
		return KindLocation
	case strings.Contains(lower, "<appmsg"):
		return KindApp
	case strings.Contains(lower, "<recordinfo"), strings.Contains(lower, "<recorditem"):
		return KindApp
	case strings.Contains(lower, "<img"):
		return KindImage
	case strings.Contains(lower, "<msg"), looksLikeRawXML(content):
		return KindText
	case strings.TrimSpace(content) != "":
		return KindText
	}
	return KindUnknown
}

func describeFile(content, body string) Description {
	content = normalizeEmbeddedXML(content)
	if parsed, ok := parseAppMsg(content); ok {
		name := firstNonEmpty(parsed.Title, parsed.AppAttach.FileName)
		size := firstNonZero(parsed.AppAttach.TotalLen, parsed.AppAttach.FileSize)
		return Description{Kind: KindFile, Body: fileBody(name, size)}
	}
	name := firstNonEmpty(elementText(content, "title"), attribute(content, "filename"))
	size := firstNonZero(parseUint(attribute(content, "filesize")), parseUint(attribute(content, "length")))
	if name != "" || size != 0 {
		return Description{Kind: KindFile, Body: fileBody(name, size)}
	}
	if text := cleanReadable(body); text != "" {
		return Description{Kind: KindFile, Body: fileBody(text, 0)}
	}
	return Description{Kind: KindFile}
}

func describeSystem(content, body string) Description {
	text := elementText(content, "replacemsg")
	if text == "" {
		text = elementText(content, "text")
	}
	if text == "" {
		text = cleanReadable(content)
	}
	if text == "" {
		text = cleanReadable(body)
	}
	text = stripTags(text)
	return Description{Kind: KindSystem, Body: prefixed("[系统]", text)}
}

func describeNameCard(content, body string) Description {
	content = normalizeEmbeddedXML(content)
	name := ""
	var card struct {
		Nickname    string `xml:"nickname,attr"`
		DisplayName string `xml:"displayname,attr"`
	}
	if decodeElement(content, "msg", &card) {
		name = firstNonEmpty(card.Nickname, card.DisplayName)
	}
	if name == "" {
		name = firstNonEmpty(attribute(content, "nickname"), elementText(content, "nickname"))
	}
	if name == "" {
		name = cleanReadable(body)
	}
	return Description{Kind: KindApp, Body: prefixed("[名片]", name)}
}

func unknownPlaceholder(messageType string) string {
	messageType = strings.TrimSpace(messageType)
	if messageType == "" {
		return "[暂不支持的消息类型]"
	}
	return "[暂不支持的消息类型：" + messageType + "]"
}

// ---- rendering -----------------------------------------------------------

func renderCurrentVoice(voice *VoiceMeta, transcript Transcript) string {
	if voice != nil {
		if voice.CancelFlag {
			return "[语音（已取消）]"
		}
		if !voice.EndFlag {
			return "[语音（未完成）]"
		}
	}
	label := voiceLabel(voice)
	switch transcriptStatus(transcript) {
	case "cancelled":
		return "[语音（已取消）]"
	case "unfinished":
		return "[语音（未完成）]"
	case "empty":
		return "[" + label + "，未识别到文字]"
	case "failed":
		return "[" + label + "，转写失败]"
	}
	if text := strings.TrimSpace(transcript.Text); text != "" {
		return "[" + label + "] " + text
	}
	return "[" + label + "]"
}

func renderQuote(quote Quote, transcript Transcript) string {
	name := strings.TrimSpace(quote.SenderName)
	if name == "" {
		name = "未知用户"
	}
	switch quote.Kind {
	case KindVoice:
		return renderQuotedVoice(name, quote.Voice, transcript)
	case KindImage:
		return "[引用 " + name + "：图片]"
	case KindVideo:
		return "[引用 " + name + "：视频]"
	case KindFile:
		return "[引用 " + name + "：文件]"
	case KindApp:
		if quote.Record != nil {
			return renderQuotedRecord(name, quote.Record)
		}
		switch quote.AppType {
		case 2:
			return "[引用 " + name + "：图片]"
		case 6:
			return "[引用 " + name + "：文件]"
		}
		return "[引用 " + name + "：" + singleLine(quote.Body) + "]"
	case KindSystem:
		return "[引用 " + name + "：" + singleLine(quote.Body) + "]"
	default:
		if quote.Record != nil {
			return renderQuotedRecord(name, quote.Record)
		}
		body := singleLine(quote.Body)
		if body == "" {
			return "[引用 " + name + "]"
		}
		return "[引用 " + name + "：" + body + "]"
	}
}

func renderQuotedVoice(name string, voice *VoiceMeta, transcript Transcript) string {
	prefix := "[引用 " + name + "：" + quotedVoiceStatus(voice, transcript) + "]"
	if quotedVoiceHasText(voice, transcript) {
		if text := strings.TrimSpace(transcript.Text); text != "" {
			return prefix + " " + text
		}
	}
	return prefix
}

func quotedVoiceStatus(voice *VoiceMeta, transcript Transcript) string {
	if voice != nil {
		if voice.CancelFlag {
			return "语音（已取消）"
		}
		if !voice.EndFlag {
			return "语音（未完成）"
		}
	}
	label := voiceLabel(voice)
	switch transcriptStatus(transcript) {
	case "cancelled":
		return "语音（已取消）"
	case "unfinished":
		return "语音（未完成）"
	case "empty":
		return label + "，未识别到文字"
	case "failed":
		return label + "，转写失败"
	}
	return label
}

func quotedVoiceHasText(voice *VoiceMeta, transcript Transcript) bool {
	if voice != nil && (voice.CancelFlag || !voice.EndFlag) {
		return false
	}
	switch transcriptStatus(transcript) {
	case "cancelled", "unfinished", "empty", "failed":
		return false
	}
	return true
}

func renderQuotedRecord(name string, record *Record) string {
	title := strings.TrimSpace(record.Title)
	if title == "" {
		title = "聊天记录"
	}
	if record.HasData {
		header := fmt.Sprintf("[引用 %s：聊天记录] %s（%d条）", name, title, recordCount(record))
		if body := expandRecordItems(record); body != "" {
			return header + "\n" + body
		}
		return header
	}
	// WeChat's <refermsg> copy of a merged record keeps only the title and a
	// <des> preview. Render that preview instead of dropping the quote content.
	if desc := strings.TrimSpace(record.Desc); desc != "" {
		return "[引用 " + name + "：聊天记录] " + title + "（仅预览）\n" + desc
	}
	return "[引用 " + name + "：聊天记录] " + title + "（内容不完整）"
}

func transcriptStatus(transcript Transcript) string {
	return strings.ToLower(strings.TrimSpace(transcript.Status))
}

// ---- text helpers ---------------------------------------------------------

func voiceLabel(voice *VoiceMeta) string {
	if voice == nil || voice.DurationMS == 0 {
		return "语音"
	}
	return "语音 " + formatDurationMS(voice.DurationMS) + " 秒"
}

func voicePlaceholder(voice *VoiceMeta) string {
	if voice == nil {
		return "[语音]"
	}
	if voice.CancelFlag {
		return "[语音（已取消）]"
	}
	if !voice.EndFlag {
		return "[语音（未完成）]"
	}
	return "[" + voiceLabel(voice) + "]"
}

func videoPlaceholder(content string) string {
	var video struct {
		PlayLength uint64 `xml:"playlength,attr"`
	}
	if !decodeElement(content, "videomsg", &video) {
		video.PlayLength = parseUint(attribute(content, "playlength"))
	}
	if video.PlayLength > 0 {
		return fmt.Sprintf("[视频 %d 秒]", video.PlayLength)
	}
	return "[视频]"
}

func locationPlaceholder(content string) string {
	var location struct {
		X       string `xml:"x,attr"`
		Y       string `xml:"y,attr"`
		Label   string `xml:"label,attr"`
		POIName string `xml:"poiname,attr"`
	}
	if !decodeElement(content, "location", &location) {
		location.X = attribute(content, "x")
		location.Y = attribute(content, "y")
		location.Label = attribute(content, "label")
		location.POIName = attribute(content, "poiname")
	}
	label := strings.TrimSpace(location.Label)
	poi := strings.TrimSpace(location.POIName)
	switch {
	case label != "" && poi != "" && label != poi:
		return "[位置] " + label + "，" + poi
	case label != "":
		return "[位置] " + label
	case poi != "":
		return "[位置] " + poi
	}
	return "[位置]"
}

func fileBody(name string, size uint64) string {
	name = strings.TrimSpace(name)
	body := "[文件]"
	if name != "" {
		body += " " + name
	}
	if size > 0 {
		formatted := formatSize(size)
		if name != "" {
			body += "（" + formatted + "）"
		} else {
			body += " " + formatted
		}
	}
	return body
}

func prefixed(label, text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return label
	}
	return label + " " + text
}

func joinTitleDes(title, des string) string {
	title = strings.TrimSpace(title)
	des = strings.TrimSpace(des)
	if title == "" {
		return des
	}
	if des == "" || des == title {
		return title
	}
	return title + " — " + des
}

func formatDurationMS(milliseconds uint64) string {
	return trimDecimal(float64(milliseconds) / 1000)
}

func formatSize(size uint64) string {
	if size == 0 {
		return ""
	}
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}
	value := float64(size)
	for _, unit := range []string{"KB", "MB", "GB", "TB"} {
		value /= 1024
		if value < 1024 || unit == "TB" {
			return trimDecimal(value) + " " + unit
		}
	}
	return fmt.Sprintf("%d B", size)
}

func trimDecimal(value float64) string {
	text := strconv.FormatFloat(value, 'f', 1, 64)
	return strings.TrimSuffix(text, ".0")
}

func singleLine(value string) string {
	value = strings.ReplaceAll(value, "\r\n", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.TrimSpace(value)
}

// ---- raw XML helpers ------------------------------------------------------

var rawXMLMarkers = []string{
	"<msg", "<sysmsg", "<appmsg", "<voicemsg", "<videomsg", "<img",
	"<location", "<recordinfo", "<recorditem", "<refermsg", "<replacemsg",
	"<dataitem", "<datalist", "<?xml",
}

var (
	rawMarkerToken = regexp.MustCompile(`(?i)<(?:msg|appmsg|refermsg|voicemsg|videomsg|sysmsg|recordinfo|recorditem|dataitem|datalist|img|location)\b`)
	xmlTagPattern  = regexp.MustCompile(`(?s)<[^>]*>`)
	sensitiveAttr  = regexp.MustCompile(`(?i)\b(?:aeskey|voiceurl|cdn[a-z0-9]*url)\s*=\s*("[^"]*"|'[^']*'|[^\s>]+)`)
	sensitiveWord  = regexp.MustCompile(`(?i)\b(?:aeskey|voiceurl)\b`)
	cdnWord        = regexp.MustCompile(`(?i)\bcdn[a-z0-9]*url\b`)
	senderPrefix   = regexp.MustCompile(`^[A-Za-z0-9_@.-]{4,}:\s*`)
)

// stripSenderPrefix removes the "wxid_xxx:" / "room@chatroom:" prefix Core may
// prepend to group message content. It only strips when the remainder looks
// like XML, so plain text such as "https://..." is left alone.
func stripSenderPrefix(content string) string {
	trimmed := strings.TrimSpace(content)
	location := senderPrefix.FindStringIndex(trimmed)
	if location == nil {
		return content
	}
	remainder := strings.TrimSpace(trimmed[location[1]:])
	if strings.HasPrefix(remainder, "<") {
		return remainder
	}
	return content
}

// normalizeEmbeddedXML strips a group sender prefix and decodes one extra
// layer of HTML escaping when the whole payload is escaped XML.
func normalizeEmbeddedXML(content string) string {
	trimmed := strings.TrimSpace(stripSenderPrefix(content))
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "&lt;") {
		if unescaped := strings.TrimSpace(html.UnescapeString(trimmed)); looksLikeRawXML(unescaped) {
			trimmed = stripSenderPrefix(unescaped)
		}
	}
	return trimmed
}

func looksLikeRawXML(value string) bool {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "<") {
		return false
	}
	lower := strings.ToLower(trimmed)
	for _, marker := range rawXMLMarkers {
		if strings.HasPrefix(lower, marker) {
			return true
		}
	}
	return false
}

func cleanReadable(value string) string {
	value = strings.TrimSpace(stripCDATA(value))
	if looksLikeRawXML(value) {
		return ""
	}
	return value
}

// plainTextContent extracts the text of a text message, including a text body
// wrapped in a <msg> element by the quote payload.
func plainTextContent(content string) string {
	content = normalizeEmbeddedXML(content)
	if !looksLikeRawXML(content) {
		return cleanReadable(content)
	}
	var parsed contentXML
	if decodeElement(content, "msg", &parsed) || decodeElement(content, "text", &parsed) {
		if text := strings.TrimSpace(parsed.Text); text != "" {
			return cleanReadable(text)
		}
		inner := strings.TrimSpace(stripCDATA(parsed.Inner))
		if inner != "" && !looksLikeRawXML(inner) {
			return cleanReadable(inner)
		}
	}
	return ""
}

func stripTags(value string) string {
	if !strings.Contains(value, "<") {
		return strings.TrimSpace(value)
	}
	var builder strings.Builder
	inTag := false
	for _, current := range value {
		switch {
		case current == '<':
			inTag = true
		case current == '>' && inTag:
			inTag = false
		case !inTag:
			builder.WriteRune(current)
		}
	}
	return strings.TrimSpace(builder.String())
}

// scrubRawFragments is the last line of defense: if any raw message fragment
// reaches a readable field, drop the tags and the sensitive attribute values.
func scrubRawFragments(value string) string {
	// A plain text message that merely mentions "aeskey" is legitimate and
	// must be preserved. Only scrub when an actual XML tag or sensitive
	// attribute assignment is present.
	if !rawMarkerToken.MatchString(value) && !sensitiveAttr.MatchString(value) {
		return value
	}
	value = xmlTagPattern.ReplaceAllString(value, "")
	value = rawMarkerToken.ReplaceAllString(value, "")
	value = sensitiveAttr.ReplaceAllString(value, "")
	value = sensitiveWord.ReplaceAllString(value, "")
	value = cdnWord.ReplaceAllString(value, "")
	return strings.TrimSpace(value)
}

// decodeElement finds the first element with the given local name and decodes
// it into target. Unlike string slicing, it follows nesting correctly, so a
// recorditem inside a recorditem does not truncate the outer element.
func decodeElement(content, tag string, target any) bool {
	decoder := xml.NewDecoder(strings.NewReader(content))
	wanted := strings.ToLower(strings.TrimSpace(tag))
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		start, ok := token.(xml.StartElement)
		if !ok || strings.ToLower(start.Name.Local) != wanted {
			continue
		}
		if err := decoder.DecodeElement(target, &start); err != nil {
			return false
		}
		return true
	}
}

func elementText(content, tag string) string {
	var parsed contentXML
	if !decodeElement(content, tag, &parsed) {
		return ""
	}
	if text := strings.TrimSpace(parsed.Text); text != "" {
		return text
	}
	inner := strings.TrimSpace(stripCDATA(parsed.Inner))
	if inner != "" && !strings.Contains(inner, "<") {
		return inner
	}
	return ""
}
