package media

import (
	"encoding/json"
	"fmt"
	"html"
	"strconv"
	"strings"
	"testing"
)

func rawValue(content string) string {
	payload, _ := json.Marshal(map[string]any{
		"content": map[string]any{"value": content},
	})
	return string(payload)
}

func describeXML(messageType, content string) Description {
	return Describe(messageType, "", rawValue(content))
}

func appContent(appType int, title, des, inner string) string {
	return `<msg><appmsg><title>` + title + `</title><des>` + des + `</des><type>` +
		strconv.Itoa(appType) + `</type>` + inner + `</appmsg></msg>`
}

func assertNoRawFragments(t *testing.T, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, fragment := range []string{
		"<msg", "</msg", "<appmsg", "<refermsg", "<voicemsg", "<sysmsg",
		"aeskey", "voiceurl", "cdnbigimgurl", "cdnmidimgurl", "cdnthumburl",
	} {
		if strings.Contains(lower, fragment) {
			t.Fatalf("output leaked %q: %q", fragment, text)
		}
	}
}

func TestDescribeText(t *testing.T) {
	description := Describe("text", "fallback", rawValue("来自 raw"))
	if description.Kind != KindText || description.Body != "来自 raw" {
		t.Fatalf("description = %+v", description)
	}
	if got := description.Render(Transcripts{}); got != "来自 raw" {
		t.Fatalf("render = %q", got)
	}
	description = Describe("1", "普通文本", "not-json")
	if description.Kind != KindText || description.Body != "普通文本" {
		t.Fatalf("fallback description = %+v", description)
	}
}

func TestDescribeNeverEmitsRawXML(t *testing.T) {
	rawText := `<msg><appmsg><title>标题</title><type>5</type></appmsg></msg>`
	description := Describe("text", rawText, "")
	if description.Body != "" {
		t.Fatalf("raw XML used as text: %q", description.Body)
	}
	assertNoRawFragments(t, description.Render(Transcripts{}))

	voiceXML := `<msg><voicemsg length="3985" voicelength="2400" voiceformat="4" ` +
		`cancelflag="0" endflag="1" fromusername="wxid_fixture" ` +
		`voiceurl="https://example.com/voice" aeskey="fixture-key"/></msg>`
	description = Describe("voice", voiceXML, "")
	if description.Kind != KindVoice || description.Body != "[语音 2.4 秒]" {
		t.Fatalf("description = %+v", description)
	}
	assertNoRawFragments(t, description.Body)
	assertNoRawFragments(t, description.Render(Transcripts{Current: Transcript{Text: "你好"}}))
}

func TestDescribeImage(t *testing.T) {
	content := `<msg><img cdnbigimgurl="https://cdn.example.com/pic.jpg" ` +
		`cdnthumburl="https://cdn.example.com/thumb.jpg" aeskey="fixture-key" ` +
		`length="2048" cdnbigimgwidth="800" cdnbigimgheight="600"/></msg>`
	description := describeXML("image", content)
	if description.Kind != KindImage || description.Body != "[图片]" {
		t.Fatalf("description = %+v", description)
	}
	if description.Image == nil || description.Image.URL != "https://cdn.example.com/pic.jpg" {
		t.Fatalf("image = %+v", description.Image)
	}
	if !description.MediaOnly() {
		t.Fatal("image must be media only")
	}
	assertNoRawFragments(t, description.Render(Transcripts{}))
}

func TestDescribeVoiceMetadataAndTranscripts(t *testing.T) {
	content := `<msg><voicemsg length="3985" voicelength="2400" voiceformat="4" ` +
		`cancelflag="0" endflag="1" fromusername="wxid_fixture"/></msg>`
	description := describeXML("voice", content)
	if description.Kind != KindVoice || description.Voice == nil {
		t.Fatalf("description = %+v", description)
	}
	if description.Voice.Length != 3985 || description.Voice.DurationMS != 2400 {
		t.Fatalf("voice length = %+v", description.Voice)
	}
	if description.Voice.Format != 4 || description.Voice.CancelFlag {
		t.Fatalf("voice format = %+v", description.Voice)
	}
	if !description.Voice.EndFlag || description.Voice.FromUser != "wxid_fixture" {
		t.Fatalf("voice flags = %+v", description.Voice)
	}
	if description.Voice.ID != 0 || description.Voice.NewID != 0 {
		t.Fatalf("current voice must not invent ids: %+v", description.Voice)
	}
	if description.MediaOnly() {
		t.Fatal("voice must not be media only")
	}

	cases := []struct {
		name       string
		transcript Transcript
		want       string
	}{
		{"text", Transcript{Text: "转写内容"}, "[语音 2.4 秒] 转写内容"},
		{"empty", Transcript{Status: "empty"}, "[语音 2.4 秒，未识别到文字]"},
		{"failed", Transcript{Status: "failed"}, "[语音 2.4 秒，转写失败]"},
		{"cancelled", Transcript{Status: "cancelled"}, "[语音（已取消）]"},
		{"unfinished", Transcript{Status: "unfinished"}, "[语音（未完成）]"},
		{"silent", Transcript{}, "[语音 2.4 秒]"},
	}
	for _, testCase := range cases {
		if got := description.Render(Transcripts{Current: testCase.transcript}); got != testCase.want {
			t.Fatalf("%s render = %q, want %q", testCase.name, got, testCase.want)
		}
	}
}

func TestVoiceEndFlagDefaults(t *testing.T) {
	description := describeXML("voice", `<msg><voicemsg length="10" voicelength="2000" voiceformat="1"/></msg>`)
	if description.Voice == nil || !description.Voice.EndFlag {
		t.Fatalf("absent endflag must mean finished: %+v", description.Voice)
	}
	if description.Voice.CancelFlag {
		t.Fatalf("absent cancelflag must mean false: %+v", description.Voice)
	}
	description = describeXML("voice", `<msg><voicemsg length="10" voicelength="2000" voiceformat="1" endflag="0" cancelflag="1"/></msg>`)
	if description.Voice == nil || description.Voice.EndFlag || !description.Voice.CancelFlag {
		t.Fatalf("explicit flags not honored: %+v", description.Voice)
	}
	if got := description.Render(Transcripts{}); got != "[语音（已取消）]" {
		t.Fatalf("cancelled render = %q", got)
	}
}

func TestDescribeVideoEmojiLocation(t *testing.T) {
	video := describeXML("video", `<msg><videomsg playlength="15" length="999"/></msg>`)
	if video.Kind != KindVideo || video.Body != "[视频 15 秒]" || !video.MediaOnly() {
		t.Fatalf("video = %+v", video)
	}
	video = describeXML("video", `<msg><videomsg length="999"/></msg>`)
	if video.Body != "[视频]" {
		t.Fatalf("video without playlength = %q", video.Body)
	}

	emoji := describeXML("emoji", `<msg><emoji md5="fixture"/></msg>`)
	if emoji.Kind != KindEmoji || emoji.Body != "[表情]" || emoji.MediaOnly() {
		t.Fatalf("emoji = %+v", emoji)
	}

	location := describeXML("location", `<msg><location x="31.2" y="121.4" label="上海市某路1号" poiname="某大厦"/></msg>`)
	if location.Kind != KindLocation || location.Body != "[位置] 上海市某路1号，某大厦" {
		t.Fatalf("location = %+v", location)
	}
	location = describeXML("location", `<msg><location x="1" y="2" poiname="某大厦"/></msg>`)
	if location.Body != "[位置] 某大厦" {
		t.Fatalf("location without label = %q", location.Body)
	}
}

func TestDescribeFile(t *testing.T) {
	content := appContent(6, "notes.pdf", "", `<appattach><totallen>2048</totallen></appattach>`)
	description := describeXML("file", content)
	if description.Kind != KindFile || description.Body != "[文件] notes.pdf（2 KB）" {
		t.Fatalf("file = %+v", description)
	}
	if !description.MediaOnly() {
		t.Fatal("file must be media only")
	}
	assertNoRawFragments(t, description.Render(Transcripts{}))
}

func TestDescribeAppSubtypes(t *testing.T) {
	cases := []struct {
		name      string
		appType   int
		title     string
		des       string
		inner     string
		wantBody  string
		wantMedia bool
		wantImage bool
	}{
		{"text", 1, "标题", "描述", "", "标题 — 描述", false, false},
		{"image", 2, "标题", "描述", `<img cdnbigimgurl="https://cdn.example.com/app.jpg" length="9"/>`, "[图片]", true, true},
		{"music", 3, "标题", "描述", "", "[音乐] 标题 — 描述", false, false},
		{"video-link", 4, "标题", "描述", "", "[视频链接] 标题 — 描述", false, false},
		{"link", 5, "标题", "描述", "", "[链接] 标题 — 描述", false, false},
		{"file", 6, "report.pdf", "", `<appattach><totallen>1024</totallen></appattach>`, "[文件] report.pdf（1 KB）", true, false},
		{"emoji", 8, "标题", "描述", "", "[表情]", false, false},
		{"location", 17, "标题", "描述", "", "[位置] 标题 — 描述", false, false},
		{"mini-program", 33, "标题", "描述", "", "[小程序] 标题 — 描述", false, false},
		{"merchant", 36, "标题", "描述", "", "[小程序] 标题 — 描述", false, false},
		{"channels", 51, "标题", "描述", "", "[视频号] 标题 — 描述", false, false},
		{"live", 53, "标题", "描述", "", "[直播] 标题", false, false},
		{"live-alt", 63, "标题", "描述", "", "[直播] 标题", false, false},
		{"gift", 124, "标题", "描述", "", "[礼物] 标题 — 描述", false, false},
		{"transfer", 2000, "", "", `<wcpayinfo><feedesc>¥12.00</feedesc></wcpayinfo>`, "[转账] ¥12.00", false, false},
		{"red-packet", 2001, "恭喜发财", "", "", "[红包] 恭喜发财", false, false},
		{"unknown", 999, "标题", "描述", "", "[应用消息 type=999] 标题 — 描述", false, false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			content := appContent(testCase.appType, testCase.title, testCase.des, testCase.inner)
			description := describeXML("app", content)
			if description.Kind != KindApp || description.AppType != testCase.appType {
				t.Fatalf("kind/appType = %s/%d", description.Kind, description.AppType)
			}
			if description.Body != testCase.wantBody {
				t.Fatalf("body = %q, want %q", description.Body, testCase.wantBody)
			}
			if description.MediaOnly() != testCase.wantMedia {
				t.Fatalf("mediaOnly = %v, want %v", description.MediaOnly(), testCase.wantMedia)
			}
			if testCase.wantImage && description.Image == nil {
				t.Fatal("expected an image")
			}
			assertNoRawFragments(t, description.Body)
			assertNoRawFragments(t, description.Render(Transcripts{}))
		})
	}
}

func TestDescribeAppDoesNotOutputURL(t *testing.T) {
	content := appContent(5, "文章标题", "摘要", `<url>https://example.com/track?id=fixture</url>`)
	description := describeXML("app", content)
	if description.Body != "[链接] 文章标题 — 摘要" {
		t.Fatalf("body = %q", description.Body)
	}
	if strings.Contains(description.Body, "track") {
		t.Fatalf("app body leaked url: %q", description.Body)
	}
}

func TestDescribeRecordCurrentIsPlaceholder(t *testing.T) {
	content := appContent(19, "群聊的聊天记录", "", `<recorditem><recordinfo>`+
		`<title>群聊的聊天记录</title><desc>预览</desc><datalist count="3">`+
		`<dataitem datatype="1"><datadesc>你好</datadesc><sourcename>用户甲</sourcename><sourcetime>2026-11-23 19:55:31</sourcetime></dataitem>`+
		`<dataitem datatype="2"><datadesc>[图片]</datadesc><sourcename>用户乙</sourcename><sourcetime>2026-11-23 19:56:02</sourcetime></dataitem>`+
		`<dataitem datatype="4"><datadesc>[视频]</datadesc><sourcename>用户乙</sourcename><sourcetime>2026-11-23 19:57:00</sourcetime></dataitem>`+
		`</datalist></recordinfo></recorditem>`)
	description := describeXML("app", content)
	if description.Kind != KindApp || description.AppType != 19 {
		t.Fatalf("description = %+v", description)
	}
	if description.Body != "[聊天记录] 群聊的聊天记录（3条）" {
		t.Fatalf("body = %q", description.Body)
	}
	if description.Record == nil || !description.Record.HasData || len(description.Record.Items) != 3 {
		t.Fatalf("record = %+v", description.Record)
	}
	if !description.MediaOnly() {
		t.Fatal("merged record must be media only")
	}
	if rendered := description.Render(Transcripts{}); strings.Contains(rendered, "- 19:55") {
		t.Fatalf("current record must not be expanded: %q", rendered)
	}
}

func TestDescribeRecordItemCDATA(t *testing.T) {
	recordInfo := `<recordinfo><title>群聊的聊天记录</title><desc>预览</desc><datalist count="2">` +
		`<dataitem datatype="1"><datadesc>消息一</datadesc><sourcename>用户甲</sourcename><sourcetime>2026-11-23 19:55:31</sourcetime></dataitem>` +
		`<dataitem datatype="1"><datadesc>消息二</datadesc><sourcename>用户乙</sourcename><sourcetime>2026-11-23 19:56:02</sourcetime></dataitem>` +
		`</datalist></recordinfo>`
	content := `<msg><appmsg><title>群聊的聊天记录</title><type>19</type><recorditem><![CDATA[` +
		recordInfo + `]]></recorditem></appmsg></msg>`

	description := describeXML("app", content)
	if description.Record == nil {
		t.Fatal("CDATA record was not parsed")
	}
	if description.Record.Title != "群聊的聊天记录" || len(description.Record.Items) != 2 {
		t.Fatalf("record = %+v", description.Record)
	}
	if description.Body != "[聊天记录] 群聊的聊天记录（2条）" {
		t.Fatalf("body = %q", description.Body)
	}

	empty := describeXML("app", `<msg><appmsg><title>空</title><type>19</type><recorditem><![CDATA[]]></recorditem></appmsg></msg>`)
	if empty.Record != nil {
		t.Fatalf("empty CDATA must not invent a record: %+v", empty.Record)
	}
	if empty.Body != "[聊天记录] 空" {
		t.Fatalf("empty body = %q", empty.Body)
	}
}

func TestRecordHeaderWithoutCount(t *testing.T) {
	record := &Record{Title: "没有条数"}
	if got := recordHeader(record); got != "[聊天记录] 没有条数" {
		t.Fatalf("header = %q", got)
	}
}

func TestDescribeQuotedRecordExpansion(t *testing.T) {
	recordXML := appContent(19, "群聊的聊天记录", "", `<recorditem><recordinfo>`+
		`<title>群聊的聊天记录</title><desc>预览</desc><datalist count="3">`+
		`<dataitem datatype="1"><datadesc>你好</datadesc><sourcename>用户甲</sourcename><sourcetime>2026-11-23 19:55:31</sourcetime></dataitem>`+
		`<dataitem datatype="2"><datadesc>[图片]</datadesc><sourcename>用户乙</sourcename><sourcetime>2026-11-23 19:56:02</sourcetime></dataitem>`+
		`<dataitem datatype="4"><datadesc>[视频]</datadesc><sourcename>用户乙</sourcename><sourcetime>2026-11-23 19:57:00</sourcetime></dataitem>`+
		`</datalist></recordinfo></recorditem>`)
	content := appContent(57, "看看这个", "", `<refermsg><type>49</type><displayname>用户甲</displayname><chatusr>wxid_fixture</chatusr><content>`+
		html.EscapeString(recordXML)+`</content></refermsg>`)
	description := describeXML("app", content)
	if description.Body != "看看这个" || description.Quote == nil {
		t.Fatalf("description = %+v", description)
	}
	if description.Quote.Record == nil || len(description.Quote.Record.Items) != 3 {
		t.Fatalf("quote record = %+v", description.Quote.Record)
	}
	rendered := description.Render(Transcripts{})
	for _, want := range []string{
		"看看这个\n",
		"[引用 用户甲：聊天记录] 群聊的聊天记录（3条）",
		"- 19:55 用户甲：你好",
		"- 19:56 用户乙：[图片]",
		"- 19:57 用户乙：[视频]",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("render missing %q: %q", want, rendered)
		}
	}
	assertNoRawFragments(t, rendered)
}

func TestRecordItemsExposeImageMetadata(t *testing.T) {
	recordXML := appContent(19, "群聊的聊天记录", "", `<recorditem><recordinfo>`+
		`<title>群聊的聊天记录</title><desc>预览</desc><datalist count="4">`+
		`<dataitem datatype="2"><cdnthumburl>thumb-a</cdnthumburl><cdndatakey>key-a</cdndatakey>`+
		`<datasize>65038</datasize><cdnthumbkey>tkey-a</cdnthumbkey><sourcename>风羽</sourcename>`+
		`<cdndataurl>data-a</cdndataurl><fullmd5>md5-a</fullmd5><sourcetime>2026-11-24 15:51:00</sourcetime></dataitem>`+
		`<dataitem datatype="2"><cdnthumburl>thumb-b</cdnthumburl><cdndatakey>key-b</cdndatakey>`+
		`<cdnthumbkey>tkey-b</cdnthumbkey><sourcename>风羽</sourcename><sourcetime>2026-11-24 15:52:00</sourcetime></dataitem>`+
		`<dataitem datatype="2"><img cdnbigimgurl="https://cdn.example.com/record.jpg" aeskey="legacy-key" length="99"/></dataitem>`+
		`<dataitem datatype="4"><datadesc>[视频]</datadesc><sourcename>风羽</sourcename><sourcetime>2026-11-24 15:53:00</sourcetime></dataitem>`+
		`</datalist></recordinfo></recorditem>`)
	description := describeXML("app", recordXML)
	if description.Record == nil {
		t.Fatal("record was not parsed")
	}
	images := description.Record.Images()
	if len(images) != 3 {
		t.Fatalf("images = %d, want 3", len(images))
	}
	first := images[0]
	if first.FileID != "data-a" || first.Key != "key-a" {
		t.Fatalf("full pair = %q/%q", first.FileID, first.Key)
	}
	if first.ThumbFileID != "thumb-a" || first.ThumbKey != "tkey-a" {
		t.Fatalf("thumb pair = %q/%q", first.ThumbFileID, first.ThumbKey)
	}
	if first.Size != 65038 || first.MD5 != "md5-a" {
		t.Fatalf("metadata = %+v", first)
	}
	if images[1].FileID != "" || images[1].ThumbFileID != "thumb-b" || images[1].ThumbKey != "tkey-b" {
		t.Fatalf("thumb-only item = %+v", images[1])
	}
	if images[2].URL != "https://cdn.example.com/record.jpg" || images[2].Key != "legacy-key" {
		t.Fatalf("nested <img> item = %+v", images[2])
	}
	quoted := describeXML("app", appContent(57, "看看这个", "", `<refermsg><type>49</type>`+
		`<displayname>用户甲</displayname><content>`+html.EscapeString(recordXML)+`</content></refermsg>`))
	rendered := quoted.Render(Transcripts{})
	for _, want := range []string{"- 15:51 风羽：[图片]", "- 15:53 风羽：[视频]"} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("render missing %q: %q", want, rendered)
		}
	}
	if len(quoted.Quote.Record.Images()) != 3 {
		t.Fatalf("quoted record images = %d, want 3", len(quoted.Quote.Record.Images()))
	}
	assertNoRawFragments(t, rendered)
}

func TestDescribeEmptyRecordDataList(t *testing.T) {
	recordXML := appContent(19, "空记录", "", `<recorditem><title>空记录</title><desc>预览内容</desc><datalist count="2"></datalist></recorditem>`)
	current := describeXML("app", recordXML)
	if current.Body != "[聊天记录] 空记录（2条）" || current.Record == nil || current.Record.HasData {
		t.Fatalf("current = %+v record=%+v", current, current.Record)
	}

	content := appContent(57, "看这个", "", `<refermsg><type>49</type><displayname>用户甲</displayname><content>`+
		html.EscapeString(recordXML)+`</content></refermsg>`)
	rendered := describeXML("app", content).Render(Transcripts{})
	for _, want := range []string{
		"[引用 用户甲：聊天记录] 空记录（仅预览）",
		"预览内容",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("render missing %q: %q", want, rendered)
		}
	}
}

func TestDescribeQuotedRecordPreviewWhenItemsMissing(t *testing.T) {
	// Real shape: the refermsg copy has the title and <des> preview but an
	// empty <recorditem>. The preview and the svrid must survive parsing.
	preview := "alei:&#x20;你在吗&#x0A;机器人:&#x20;在的"
	recordXML := appContent(19, "alei与机器人的聊天记录", preview, `<recorditem></recorditem>`)
	content := appContent(57, "这帮人叽里咕噜说啥呢", "", `<refermsg><type>49</type>`+
		`<svrid>2625428007617914798</svrid><displayname>alei</displayname>`+
		`<chatusr>wxid_peer</chatusr><content>`+html.EscapeString(recordXML)+`</content></refermsg>`)
	description := describeXML("app", content)
	quote := description.Quote
	if quote == nil || quote.Record == nil {
		t.Fatalf("quote = %+v", quote)
	}
	if quote.Record.HasData {
		t.Fatalf("empty recorditem must not report data: %+v", quote.Record)
	}
	if quote.Record.Title != "alei与机器人的聊天记录" || !strings.Contains(quote.Record.Desc, "你在吗") {
		t.Fatalf("record = %+v", quote.Record)
	}
	if quote.ID != 2625428007617914798 {
		t.Fatalf("quote id = %d", quote.ID)
	}
	rendered := description.Render(Transcripts{})
	for _, want := range []string{
		"这帮人叽里咕噜说啥呢",
		"[引用 alei：聊天记录] alei与机器人的聊天记录（仅预览）",
		"alei: 你在吗\n机器人: 在的",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("render missing %q: %q", want, rendered)
		}
	}
	assertNoRawFragments(t, rendered)
}

func TestDescribeRecordTruncation(t *testing.T) {
	var builder strings.Builder
	builder.WriteString(`<msg><appmsg><title>长记录</title><type>19</type><recorditem><title>长记录</title><datalist count="150">`)
	for index := 0; index < 150; index++ {
		fmt.Fprintf(&builder, `<dataitem datatype="1"><datadesc>消息%d</datadesc><sourcename>用户</sourcename><sourcetime>2026-11-23 19:55:31</sourcetime></dataitem>`, index)
	}
	builder.WriteString(`</datalist></recorditem></appmsg></msg>`)
	content := appContent(57, "看记录", "", `<refermsg><type>49</type><displayname>用户甲</displayname><content>`+
		html.EscapeString(builder.String())+`</content></refermsg>`)
	rendered := describeXML("app", content).Render(Transcripts{})
	if got := strings.Count(rendered, "\n- "); got != 100 {
		t.Fatalf("rendered %d items, want 100: %q", got, rendered)
	}
	if !strings.Contains(rendered, "…（已省略 50 条）") {
		t.Fatalf("missing truncation note: %q", rendered)
	}

	var byteBuilder strings.Builder
	byteBuilder.WriteString(`<msg><appmsg><title>大记录</title><type>19</type><recorditem><title>大记录</title><datalist count="30">`)
	payload := strings.Repeat("x", 1000)
	for index := 0; index < 30; index++ {
		fmt.Fprintf(&byteBuilder, `<dataitem datatype="1"><datadesc>%s</datadesc><sourcename>用户</sourcename><sourcetime>2026-11-23 19:55:31</sourcetime></dataitem>`, payload)
	}
	byteBuilder.WriteString(`</datalist></recorditem></appmsg></msg>`)
	content = appContent(57, "看记录", "", `<refermsg><type>49</type><displayname>用户甲</displayname><content>`+
		html.EscapeString(byteBuilder.String())+`</content></refermsg>`)
	rendered = describeXML("app", content).Render(Transcripts{})
	if !strings.Contains(rendered, "已省略") {
		t.Fatalf("missing byte-limit truncation: %q", rendered)
	}
}

func TestDescribeNestedRecordOneLevel(t *testing.T) {
	inner := `<recordinfo><title>子记录</title><datalist count="1">` +
		`<dataitem datatype="1"><datadesc>子消息</datadesc><sourcename>子用户</sourcename><sourcetime>2026-11-23 20:01:00</sourcetime></dataitem>` +
		`</datalist></recordinfo>`
	recordXML := appContent(19, "外层记录", "", `<recorditem><recordinfo><title>外层记录</title><datalist count="1">`+
		`<dataitem datatype="1"><datadesc>外层消息</datadesc><sourcename>外层用户</sourcename><sourcetime>2026-11-23 19:55:00</sourcetime></dataitem>`+
		`<dataitem datatype="1"><datadesc>嵌套</datadesc><sourcename>外层用户</sourcename><sourcetime>2026-11-23 19:56:00</sourcetime>`+
		inner+`</dataitem>`+
		`</datalist></recordinfo></recorditem>`)
	content := appContent(57, "看记录", "", `<refermsg><type>49</type><displayname>用户甲</displayname><content>`+
		html.EscapeString(recordXML)+`</content></refermsg>`)
	rendered := describeXML("app", content).Render(Transcripts{})
	if !strings.Contains(rendered, "[聊天记录] 子记录（1条）") {
		t.Fatalf("nested header missing: %q", rendered)
	}
	if !strings.Contains(rendered, "  - 20:01 子用户：子消息") {
		t.Fatalf("nested item not indented: %q", rendered)
	}
}

func TestDescribeQuoteVariants(t *testing.T) {
	textQuote := `<msg><appmsg><title>我的正文</title><type>57</type><refermsg>` +
		`<type>1</type><displayname>张三</displayname><chatusr>wxid_fixture</chatusr>` +
		`<content>&lt;msg&gt;原文&lt;/msg&gt;</content></refermsg></appmsg></msg>`
	description := describeXML("app", textQuote)
	if description.Quote == nil || description.Quote.Kind != KindText || description.Quote.Body != "原文" {
		t.Fatalf("text quote = %+v", description.Quote)
	}
	if got := description.Render(Transcripts{}); got != "我的正文\n[引用 张三：原文]" {
		t.Fatalf("text quote render = %q", got)
	}

	cdataQuote := `<msg><appmsg><title>正文</title><type>57</type><refermsg>` +
		`<type>1</type><displayname>张三</displayname><content><![CDATA[CDATA 原文]]></content>` +
		`</refermsg></appmsg></msg>`
	if got := describeXML("app", cdataQuote).Render(Transcripts{}); got != "正文\n[引用 张三：CDATA 原文]" {
		t.Fatalf("cdata quote render = %q", got)
	}

	imageQuote := `<msg><appmsg><title>看图</title><type>57</type><refermsg>` +
		`<type>3</type><displayname>张三</displayname><chatusr>wxid_fixture</chatusr>` +
		`<content>&lt;msg&gt;&lt;img cdnbigimgurl="https://cdn.example.com/q.jpg" length="5"/&gt;&lt;/msg&gt;</content>` +
		`</refermsg></appmsg></msg>`
	description = describeXML("app", imageQuote)
	if description.Quote == nil || description.Quote.Kind != KindImage || description.Quote.Image == nil {
		t.Fatalf("image quote = %+v", description.Quote)
	}
	if got := description.Render(Transcripts{}); got != "看图\n[引用 张三：图片]" {
		t.Fatalf("image quote render = %q", got)
	}

	voiceQuote := `<msg><appmsg><title>听语音</title><type>57</type><refermsg>` +
		`<type>34</type><svrid>111</svrid><newid>222</newid><displayname>张三</displayname><chatusr>wxid_fixture</chatusr>` +
		`<content>&lt;msg&gt;&lt;voicemsg length="100" voicelength="2400" voiceformat="4"/&gt;&lt;/msg&gt;</content>` +
		`</refermsg></appmsg></msg>`
	description = describeXML("app", voiceQuote)
	if description.Quote == nil || description.Quote.Voice == nil {
		t.Fatalf("voice quote = %+v", description.Quote)
	}
	if description.Quote.Voice.ID != 111 || description.Quote.Voice.NewID != 222 {
		t.Fatalf("voice quote ids = %+v", description.Quote.Voice)
	}
	if got := description.Render(Transcripts{Quoted: Transcript{Text: "你好"}}); got != "听语音\n[引用 张三：语音 2.4 秒] 你好" {
		t.Fatalf("voice quote render = %q", got)
	}
}

func TestDescribeChatroomPrefix(t *testing.T) {
	content := "wxid_fixtureuser:\n" + appContent(57, "正文", "", `<refermsg><type>1</type><displayname>张三</displayname><content>引用文本</content></refermsg>`)
	description := Describe("49", "fallback", rawValue(content))
	if description.Body != "正文" || description.Quote == nil || description.Quote.Body != "引用文本" {
		t.Fatalf("description = %+v quote=%+v", description, description.Quote)
	}
	if got := description.Render(Transcripts{}); got != "正文\n[引用 张三：引用文本]" {
		t.Fatalf("render = %q", got)
	}

	// A room id prefix works the same way.
	content = "fixture_room@chatroom:\n" + `<msg><voicemsg length="10" voicelength="2000" voiceformat="1"/></msg>`
	description = Describe("34", "", rawValue(content))
	if description.Voice == nil || description.Voice.DurationMS != 2000 {
		t.Fatalf("prefixed voice = %+v", description.Voice)
	}
}

func TestDescribeSystemAndOtherTypes(t *testing.T) {
	sysmsg := `<sysmsg type="revokemsg"><revokemsg><replacemsg><![CDATA["用户甲" 撤回了一条消息]]></replacemsg></revokemsg></sysmsg>`
	description := describeXML("10002", sysmsg)
	if description.Kind != KindSystem || description.Body != `[系统] "用户甲" 撤回了一条消息` {
		t.Fatalf("10002 = %+v", description)
	}
	assertNoRawFragments(t, description.Body)

	description = Describe("10000", "你已添加了张三", "")
	if description.Kind != KindSystem || description.Body != "[系统] 你已添加了张三" {
		t.Fatalf("10000 = %+v", description)
	}

	friend := describeXML("37", `<msg type="37"/>`)
	if friend.Kind != KindSystem || friend.Body != "[好友申请]" {
		t.Fatalf("37 = %+v", friend)
	}
	card := describeXML("42", `<msg username="wxid_fixture" nickname="李四"/>`)
	if card.Kind != KindApp || card.Body != "[名片] 李四" || card.MediaOnly() {
		t.Fatalf("42 = %+v", card)
	}
	call := describeXML("50", `<msg type="50"/>`)
	if call.Kind != KindSystem || call.Body != "[通话]" {
		t.Fatalf("50 = %+v", call)
	}
	read := describeXML("51", `<msg type="51"/>`)
	if read.Kind != KindSystem || read.Body != "" {
		t.Fatalf("51 = %+v", read)
	}
	unknown := describeXML("99999", `<msg type="99999"/>`)
	if unknown.Kind != KindUnknown || unknown.Body != "[暂不支持的消息类型：99999]" {
		t.Fatalf("unknown = %+v", unknown)
	}
}

func TestDescriptionMediaOnly(t *testing.T) {
	cases := []struct {
		description Description
		want        bool
	}{
		{Description{Kind: KindImage}, true},
		{Description{Kind: KindVideo}, true},
		{Description{Kind: KindFile}, true},
		{Description{Kind: KindApp, AppType: 2}, true},
		{Description{Kind: KindApp, AppType: 6}, true},
		{Description{Kind: KindApp, AppType: 19}, true},
		{Description{Kind: KindApp, AppType: 4}, false},
		{Description{Kind: KindApp, AppType: 8}, false},
		{Description{Kind: KindVoice}, false},
		{Description{Kind: KindText}, false},
		{Description{Kind: KindSystem}, false},
	}
	for _, testCase := range cases {
		if got := testCase.description.MediaOnly(); got != testCase.want {
			t.Fatalf("%+v mediaOnly = %v, want %v", testCase.description, got, testCase.want)
		}
	}
}

func TestParseQuotePopulatesNewFields(t *testing.T) {
	content := `<msg><refermsg><type>34</type><svrid>111</svrid><newid>222</newid>` +
		`<displayname>张三</displayname><chatusr>wxid_fixture</chatusr>` +
		`<content>&lt;msg&gt;&lt;voicemsg length="100" voicelength="2400" voiceformat="4"/&gt;&lt;/msg&gt;</content>` +
		`</refermsg></msg>`
	quote, err := ParseQuote([]byte(rawValue(content)))
	if err != nil {
		t.Fatalf("parse quote: %v", err)
	}
	if quote.Kind != KindVoice || quote.Type != "voice" {
		t.Fatalf("quote kind/type = %s/%s", quote.Kind, quote.Type)
	}
	if quote.Voice == nil || quote.Voice.ID != 111 || quote.Voice.NewID != 222 {
		t.Fatalf("quote voice = %+v", quote.Voice)
	}
	if quote.Body != "[语音 2.4 秒]" || quote.SenderName != "张三" {
		t.Fatalf("quote = %+v", quote)
	}
	assertNoRawFragments(t, quote.Body)
}

func TestRenderEmptyBodyWithQuote(t *testing.T) {
	description := Description{
		Kind: KindText,
		Quote: &Quote{
			SenderName: "张三",
			Kind:       KindText,
			Body:       "引用正文",
		},
	}
	if got := description.Render(Transcripts{}); got != "[引用 张三：引用正文]" {
		t.Fatalf("render = %q", got)
	}
}
