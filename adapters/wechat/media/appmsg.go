package media

import (
	"fmt"
	"strings"
)

type appMsgXML struct {
	Type              int              `xml:"type"`
	Title             string           `xml:"title"`
	Des               string           `xml:"des"`
	URL               string           `xml:"url"`
	LowURL            string           `xml:"lowurl"`
	SourceDisplayName string           `xml:"sourcedisplayname"`
	AppName           string           `xml:"weappinfo>appname"`
	FinderFeed        finderFeedXML    `xml:"finderFeed"`
	AppAttach         appAttachXML     `xml:"appattach"`
	WCpayInfo         wcpayInfoXML     `xml:"wcpayinfo"`
	RecordInfo        recordInfoXML    `xml:"recordinfo"`
	RecordItem        appRecordItemXML `xml:"recorditem"`
	ReferMsg          referMsgXML      `xml:"refermsg"`
}

type finderFeedXML struct {
	Nickname string `xml:"nickname"`
	Desc     string `xml:"desc"`
}

type appAttachXML struct {
	TotalLen uint64 `xml:"totallen"`
	FileSize uint64 `xml:"filesize"`
	FileName string `xml:"filename"`
	FileExt  string `xml:"fileext"`
}

type wcpayInfoXML struct {
	Feedesc    string `xml:"feedesc"`
	PaySubType int    `xml:"paysubtype"`
}

type referMsgXML struct {
	Type        string     `xml:"type"`
	SvrID       uint64     `xml:"svrid"`
	NewID       uint64     `xml:"newid"`
	FromUser    string     `xml:"fromusr"`
	ChatUser    string     `xml:"chatusr"`
	DisplayName string     `xml:"displayname"`
	CreateTime  uint64     `xml:"createtime"`
	Content     contentXML `xml:"content"`
}

// describeApp renders an <appmsg> according to its direct <type> child. The
// subtype must come from the appmsg element itself: red packets and quotes can
// contain other nested <type> fields.
func describeApp(content, body string) Description {
	parsed, ok := parseAppMsg(content)
	if !ok {
		if text := cleanReadable(body); text != "" {
			return Description{Kind: KindText, Body: text}
		}
		return Description{Kind: KindApp, Body: "[应用消息]"}
	}

	description := Description{Kind: KindApp, AppType: parsed.Type}
	description.LinkURL = appLinkURL(parsed)
	switch parsed.Type {
	case 1:
		description.Body = joinTitleDes(parsed.Title, parsed.Des)
	case 2:
		description.Body = "[图片]"
		element := appMsgElement(content)
		description.Image = extractImage(element)
		if description.Image == nil {
			description.Image = extractImage(content)
		}
	case 3:
		description.Body = prefixed("[音乐]", joinTitleDes(parsed.Title, parsed.Des))
	case 4:
		description.Body = prefixed("[视频链接]", joinTitleDes(parsed.Title, parsed.Des))
	case 5:
		description.Body = prefixed("[链接]", joinTitleDes(parsed.Title, parsed.Des))
	case 6:
		name := firstNonEmpty(parsed.Title, parsed.AppAttach.FileName)
		size := firstNonZero(parsed.AppAttach.TotalLen, parsed.AppAttach.FileSize)
		description.Body = fileBody(name, size)
	case 8:
		description.Body = "[表情]"
	case 17:
		description.Body = prefixed("[位置]", joinTitleDes(parsed.Title, parsed.Des))
	case 19:
		record := recordFromContent(content)
		description.Record = record
		if record != nil {
			description.Body = recordHeader(record)
		} else {
			description.Body = prefixed("[聊天记录]", parsed.Title)
		}
	case 33, 36:
		description.Body = miniProgramBody(parsed)
	case 51:
		description.Body = channelsBody(parsed)
	case 53, 63:
		description.Body = prefixed("[直播]", firstNonEmpty(parsed.Title, parsed.Des))
	case 57:
		description.Body = firstNonEmpty(parsed.Title, parsed.Des)
		if strings.Contains(strings.ToLower(appMsgElement(content)), "<refermsg") {
			description.Quote = parseReferMsg(parsed.ReferMsg)
		}
	case 124:
		description.Body = prefixed("[礼物]", joinTitleDes(parsed.Title, parsed.Des))
	case 2000:
		fee := firstNonEmpty(parsed.WCpayInfo.Feedesc, parsed.Title, parsed.Des)
		description.Body = prefixed("[转账]", fee)
	case 2001:
		description.Body = prefixed("[红包]", firstNonEmpty(parsed.Title, parsed.Des))
	default:
		label := "[应用消息]"
		if parsed.Type != 0 {
			label = fmt.Sprintf("[应用消息 type=%d]", parsed.Type)
		}
		description.Body = prefixed(label, joinTitleDes(parsed.Title, parsed.Des))
	}
	description.Body = strings.TrimSpace(description.Body)
	return description
}

// miniProgramBody keeps the mini program's own name, because type 33 cards
// carry a "please upgrade WeChat" placeholder URL and the title alone often
// reads like an unrelated sentence.
func miniProgramBody(parsed appMsgXML) string {
	source := firstNonEmpty(parsed.AppName, parsed.SourceDisplayName)
	title := strings.TrimSpace(parsed.Title)
	if placeholderTitle(title) {
		title = ""
	}
	body := prefixed("[小程序]", joinTitleDes(title, parsed.Des))
	if source != "" {
		if body == "[小程序]" {
			body += " " + source
		} else {
			body += "（" + source + "）"
		}
	}
	return body
}

// channelsBody prefers the feed author over the card title: WeChat writes
// "当前版本不支持展示该内容" into type 51 titles on clients it considers old.
func channelsBody(parsed appMsgXML) string {
	author := strings.TrimSpace(parsed.FinderFeed.Nickname)
	desc := strings.TrimSpace(parsed.FinderFeed.Desc)
	if author != "" {
		body := "[视频号] " + author
		if desc != "" {
			body += "：" + desc
		}
		return body
	}
	title := strings.TrimSpace(parsed.Title)
	if placeholderTitle(title) {
		title = ""
	}
	return prefixed("[视频号]", joinTitleDes(title, parsed.Des))
}

func placeholderTitle(title string) bool {
	return strings.Contains(title, "当前版本不支持展示该内容") ||
		strings.Contains(title, "请升级至最新版本")
}

func parseAppMsg(content string) (appMsgXML, bool) {
	content = normalizeEmbeddedXML(content)
	var parsed appMsgXML
	if decodeElement(content, "appmsg", &parsed) {
		return parsed, true
	}
	element := appMsgElement(content)
	if element == "" {
		return parsed, false
	}
	// Fall back to tolerant per-field extraction for malformed XML.
	parsed.Type = int(parseUint(elementText(element, "type")))
	parsed.Title = elementText(element, "title")
	parsed.Des = elementText(element, "des")
	parsed.URL = elementText(element, "url")
	parsed.LowURL = elementText(element, "lowurl")
	parsed.SourceDisplayName = elementText(element, "sourcedisplayname")
	parsed.AppName = elementText(element, "appname")
	return parsed, true
}

func appMsgElement(content string) string {
	content = normalizeEmbeddedXML(content)
	if element := findElement(content, "appmsg"); element != "" {
		return element
	}
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(strings.ToLower(trimmed), "<appmsg") {
		return trimmed
	}
	return ""
}

func parseReferMsg(refer referMsgXML) *Quote {
	content := firstNonEmpty(refer.Content.Text, stripCDATA(refer.Content.Inner))
	content = normalizeEmbeddedXML(content)
	if strings.TrimSpace(content) == "" &&
		strings.TrimSpace(refer.DisplayName) == "" &&
		strings.TrimSpace(refer.Type) == "" {
		return nil
	}

	description := describeQuoted(refer.Type, content)
	quote := &Quote{
		SenderID:   firstNonEmpty(refer.ChatUser, refer.FromUser),
		SenderName: strings.TrimSpace(refer.DisplayName),
		Kind:       description.Kind,
		AppType:    description.AppType,
		Body:       scrubRawFragments(description.Body),
		LinkURL:    description.LinkURL,
		Type:       string(description.Kind),
		Text:       content,
		Image:      description.Image,
		Voice:      description.Voice,
		Record:     description.Record,
		ContentXML: content,
		ID:         refer.SvrID,
		NewID:      refer.NewID,
	}
	if quote.Voice != nil {
		quote.Voice.ID = refer.SvrID
		quote.Voice.NewID = refer.NewID
	}
	if quote.Image != nil {
		quote.Image.ID = refer.SvrID
		quote.Image.NewID = refer.NewID
		quote.Image.Sender = firstNonEmpty(refer.ChatUser, refer.FromUser)
	}
	return quote
}
