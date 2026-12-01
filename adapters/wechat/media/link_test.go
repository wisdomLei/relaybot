package media

import (
	"html"
	"strings"
	"testing"
)

func TestTextLinkURLs(t *testing.T) {
	text := "看这个 https://b23.tv/a14dv7R ，还有 https://example.com/a?x=1&amp;y=2#rd。" +
		"重复一次 https://example.com/a?x=1&y=2"
	got := TextLinkURLs(text)
	want := []string{"https://b23.tv/a14dv7R", "https://example.com/a?x=1&y=2"}
	if len(got) != len(want) {
		t.Fatalf("links = %#v", got)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("links = %#v, want %#v", got, want)
		}
	}
}

func TestTextLinkURLsStopsAtChineseTextAndPunctuation(t *testing.T) {
	got := TextLinkURLs("地址是 https://www.bilibili.com/video/BV1nQnT6VEUU/然后继续")
	if len(got) != 1 || got[0] != "https://www.bilibili.com/video/BV1nQnT6VEUU/" {
		t.Fatalf("links = %#v", got)
	}
	got = TextLinkURLs("尾句 https://example.com/report.")
	if len(got) != 1 || got[0] != "https://example.com/report" {
		t.Fatalf("links = %#v", got)
	}
}

func TestTextLinkURLsDropsPlaceholderAndPaymentLinks(t *testing.T) {
	text := strings.Join([]string{
		"https://support.weixin.qq.com/security/readtemplate?t=upgrade",
		"https://wxapp.tc.qq.com/251/20302/stodownload?encfilekey=x",
		"https://wxapp.tenpay.com/mmpayhb/wxhb_personalreceive?sendid=1",
		"https://mp.weixin.qq.com/mp/waerrpage?appid=wx1",
		"javascript:alert(1)",
		"file:///etc/passwd",
	}, " ")
	if got := TextLinkURLs(text); len(got) != 0 {
		t.Fatalf("placeholder links = %#v", got)
	}
}

func TestDescribeLinkExposesPublicURLButNotInBody(t *testing.T) {
	content := appContent(5, "文章标题", "摘要",
		`<url>https://mp.weixin.qq.com/s?__biz=abc&amp;mid=1&amp;chksm=def#rd</url>`)
	description := describeXML("app", content)
	if description.Body != "[链接] 文章标题 — 摘要" {
		t.Fatalf("body = %q", description.Body)
	}
	if description.LinkURL != "https://mp.weixin.qq.com/s?__biz=abc&mid=1&chksm=def" {
		t.Fatalf("link = %q", description.LinkURL)
	}
	if strings.Contains(description.Render(Transcripts{}), "mp.weixin.qq.com") {
		t.Fatalf("ordinary text leaked the link: %q", description.Render(Transcripts{}))
	}

	video := describeXML("app", appContent(4, "视频", "", `<url>https://b23.tv/a14dv7R</url>`))
	if video.LinkURL != "https://b23.tv/a14dv7R" {
		t.Fatalf("video link = %q", video.LinkURL)
	}
	shop := describeXML("app", appContent(36, "店铺", "",
		`<url>https://m.dianping.com/shopinfo/abc?msource=share</url>`+
			`<weappinfo><appname>大众点评</appname></weappinfo>`))
	if shop.LinkURL != "https://m.dianping.com/shopinfo/abc?msource=share" {
		t.Fatalf("shop link = %q", shop.LinkURL)
	}
	if shop.Body != "[小程序] 店铺（大众点评）" {
		t.Fatalf("shop body = %q", shop.Body)
	}
}

func TestDescribeLinkRejectsUnsupportedCards(t *testing.T) {
	cases := []struct {
		name    string
		appType int
		inner   string
	}{
		{"red-packet", 2001, `<url>https://wxapp.tenpay.com/mmpayhb/wxhb_personalreceive?sendid=1</url>`},
		{"transfer", 2000, `<url>https://wxapp.tenpay.com/mmpayhb/wxhb_personalreceive?sendid=1</url>`},
		{"gift", 124, `<url>https://support.weixin.qq.com/security/readtemplate?t=upgrade</url>`},
		{"record", 19, `<url>https://support.weixin.qq.com/cgi-bin/mmsupport-bin/readtemplate?t=record</url>`},
		{"mini-program", 33, `<url>https://mp.weixin.qq.com/mp/waerrpage?appid=wx1</url>`},
		{"channels", 51, `<url>https://support.weixin.qq.com/security/readtemplate?t=upgrade</url>`},
		{"image", 2, `<url>https://wxapp.tenpay.com/mmpayhb/wxhb_personalreceive?sendid=1</url>`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			description := describeXML("app", appContent(testCase.appType, "标题", "", testCase.inner))
			if description.LinkURL != "" {
				t.Fatalf("link = %q", description.LinkURL)
			}
		})
	}
	unsafe := describeXML("app", appContent(5, "标题", "",
		`<url>javascript:alert(1)</url>`))
	if unsafe.LinkURL != "" {
		t.Fatalf("unsafe link = %q", unsafe.LinkURL)
	}
}

func TestDescribeQuotedLinkExposesURL(t *testing.T) {
	quoted := `<msg><appmsg><title>文章</title><type>5</type>` +
		`<url>https://example.com/a?x=1&amp;y=2#rd</url></appmsg></msg>`
	content := appContent(57, "分析这个", "", `<refermsg><type>49</type>`+
		`<displayname>用户甲</displayname><content>`+html.EscapeString(quoted)+
		`</content></refermsg>`)
	description := describeXML("app", content)
	if description.Quote == nil {
		t.Fatal("missing quote")
	}
	if description.Quote.LinkURL != "https://example.com/a?x=1&y=2" {
		t.Fatalf("quote link = %q", description.Quote.LinkURL)
	}
	if strings.Contains(description.Render(Transcripts{}), "example.com") {
		t.Fatalf("quote text leaked the link: %q", description.Render(Transcripts{}))
	}
}

func TestDescribeChannelsUsesFeedAuthor(t *testing.T) {
	content := appContent(51, "当前版本不支持展示该内容，请升级至最新版本。", "",
		`<finderFeed><nickname>真探-蛋蛋哥</nickname><desc>兄弟们，我又来了！</desc></finderFeed>`+
			`<url>https://support.weixin.qq.com/security/readtemplate?t=upgrade</url>`)
	description := describeXML("app", content)
	if description.Body != "[视频号] 真探-蛋蛋哥：兄弟们，我又来了！" {
		t.Fatalf("body = %q", description.Body)
	}
	if description.LinkURL != "" {
		t.Fatalf("channels link = %q", description.LinkURL)
	}
}

func TestDescribeMiniProgramAddsSource(t *testing.T) {
	content := appContent(33, "快用这个，别再苦等公交了", "",
		`<sourcedisplayname>车来了精准实时公交</sourcedisplayname>`+
			`<url>https://mp.weixin.qq.com/mp/waerrpage?appid=wx1</url>`)
	description := describeXML("app", content)
	if description.Body != "[小程序] 快用这个，别再苦等公交了（车来了精准实时公交）" {
		t.Fatalf("body = %q", description.Body)
	}
	if description.LinkURL != "" {
		t.Fatalf("mini program link = %q", description.LinkURL)
	}
}
