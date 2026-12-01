package media

import (
	"encoding/json"
	"errors"
	"net"
	"testing"
)

func TestParseQuoteExtractsImage(t *testing.T) {
	content := `<msg><appmsg><title>一张图</title></appmsg><refermsg>` +
		`<type>3</type><svrid>123</svrid><newid>456</newid>` +
		`<fromusr>wxid_sender</fromusr><chatusr>wxid_sender</chatusr>` +
		`<displayname>张三</displayname>` +
		`<content>&lt;msg&gt;&lt;img cdnbigimgurl="https://cdn.example.com/a.jpg" aeskey="key1" length="2048" cdnbigimgwidth="800" cdnbigimgheight="600"&gt;&lt;/img&gt;&lt;/msg&gt;</content>` +
		`</refermsg></msg>`
	raw, _ := json.Marshal(map[string]any{"content": content, "msg_type": 49})
	quote, err := ParseQuote(raw)
	if err != nil {
		t.Fatalf("parse quote: %v", err)
	}
	if quote.Type != "image" || quote.Image == nil {
		t.Fatalf("quote did not expose an image: %+v", quote)
	}
	if quote.Image.URL != "https://cdn.example.com/a.jpg" {
		t.Fatalf("url = %q", quote.Image.URL)
	}
	if quote.Image.Key != "key1" || quote.Image.Size != 2048 {
		t.Fatalf("metadata mismatch: %+v", quote.Image)
	}
	if quote.Image.ID != 123 || quote.Image.NewID != 456 || quote.Image.Sender != "wxid_sender" {
		t.Fatalf("message identity mismatch: %+v", quote.Image)
	}
	if quote.SenderName != "张三" {
		t.Fatalf("sender name = %q", quote.SenderName)
	}
}

func TestParseQuoteKeepsCDNFileID(t *testing.T) {
	fileID := "305f020100044b30490201000204aa9acd7e"
	content := `<msg><appmsg><title>记录</title><type>57</type><refermsg>` +
		`<type>3</type><svrid>3172569774628413387</svrid>` +
		`<fromusr>room@chatroom</fromusr><chatusr>wxid_sender</chatusr>` +
		`<content>&lt;msg&gt;&lt;img aeskey="00112233445566778899aabbccddeeff" cdnthumburl="` + fileID + `" cdnmidimgurl="` + fileID + `" length="233341"&gt;&lt;/img&gt;&lt;/msg&gt;</content>` +
		`</refermsg></appmsg></msg>`
	raw, _ := json.Marshal(map[string]any{"content": content})
	quote, err := ParseQuote(raw)
	if err != nil {
		t.Fatalf("parse quote: %v", err)
	}
	if quote.Image == nil {
		t.Fatal("quote did not expose an image")
	}
	if quote.Image.URL != "" || quote.Image.ThumbURL != "" {
		t.Fatalf("opaque CDN tokens must not be treated as URLs: %+v", quote.Image)
	}
	if quote.Image.FileID != fileID {
		t.Fatalf("file id = %q", quote.Image.FileID)
	}
	if quote.Image.Key != "00112233445566778899aabbccddeeff" || quote.Image.Size != 233341 {
		t.Fatalf("metadata mismatch: %+v", quote.Image)
	}
	if quote.Image.ID != 3172569774628413387 || quote.Image.Sender != "wxid_sender" {
		t.Fatalf("message identity mismatch: %+v", quote.Image)
	}
}

func TestParseQuoteFromCDATA(t *testing.T) {
	content := `<msg><refermsg><type>3</type><content><![CDATA[<msg><img cdnbigimgurl="https://cdn.example.com/b.png" length="99"/></msg>]]></content></refermsg></msg>`
	raw, _ := json.Marshal(map[string]any{"content": content})
	quote, err := ParseQuote(raw)
	if err != nil {
		t.Fatalf("parse quote: %v", err)
	}
	if quote.Image == nil || quote.Image.URL != "https://cdn.example.com/b.png" {
		t.Fatalf("image = %+v", quote.Image)
	}
}

func TestParseQuoteRejectsNonQuote(t *testing.T) {
	if _, err := ParseQuote([]byte(`{"content":"普通文本"}`)); !errors.Is(err, ErrNoQuote) {
		t.Fatalf("err = %v, want ErrNoQuote", err)
	}
}

func TestParseCurrentImage(t *testing.T) {
	content := `<msg><img cdnbigimgurl="https://cdn.example.com/c.jpg" cdnthumburl="https://cdn.example.com/c-thumb.jpg" cdnbigimgmd5="abc" cdnbigimgsize="4096"/></msg>`
	raw, _ := json.Marshal(map[string]any{"content": content})
	image, err := ParseCurrentImage(raw)
	if err != nil {
		t.Fatalf("parse image: %v", err)
	}
	if image.URL != "https://cdn.example.com/c.jpg" || image.ThumbURL != "https://cdn.example.com/c-thumb.jpg" {
		t.Fatalf("image = %+v", image)
	}
	if image.MD5 != "abc" || image.Size != 4096 {
		t.Fatalf("image metadata = %+v", image)
	}
}

func TestParseCurrentImageEscapedAttributes(t *testing.T) {
	content := `<msg><img cdnbigimgurl="https://cdn.example.com/d.jpg?a=1&amp;b=2" length="12"></img></msg>`
	image := extractImage(content)
	if image == nil || image.URL != "https://cdn.example.com/d.jpg?a=1&b=2" {
		t.Fatalf("image = %+v", image)
	}
}

func TestValidateURL(t *testing.T) {
	if _, err := ValidateURL("file:///etc/passwd"); err == nil {
		t.Fatal("file URL should be rejected")
	}
	if _, err := ValidateURL("https://cdn.example.com/x.jpg"); err != nil {
		t.Fatalf("https URL rejected: %v", err)
	}
}

func TestPublicIP(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1":       false,
		"203.0.113.10":    false,
		"10.0.0.5":        false,
		"172.16.0.1":      false,
		"169.254.169.254": false,
		"100.64.0.1":      false,
		"0.0.0.0":         false,
		"8.8.8.8":         true,
		"1.1.1.1":         true,
	}
	for raw, want := range cases {
		ip := net.ParseIP(raw)
		if ip == nil {
			t.Fatalf("parse %s", raw)
		}
		if got := publicIP(ip); got != want {
			t.Fatalf("publicIP(%s) = %v, want %v", raw, got, want)
		}
	}
}
