package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSyncRequiresZeroCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":-1,"message":"没登录呢~"}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	err := client.StreamMessages(context.Background(), func(Incoming) {})
	var notLoggedIn *NotLoggedInError
	if err == nil || !errors.As(err, &notLoggedIn) {
		t.Fatalf("expected not-logged-in error, got %v", err)
	}
}

func TestCoreErrorKeepsValidationFailuresOutOfNotLoggedIn(t *testing.T) {
	err := coreError(-1, "refer_id为必填字段")
	if IsNotLoggedIn(err) {
		t.Fatalf("validation failure was mislabeled as not logged in: %v", err)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Message != "refer_id为必填字段" {
		t.Fatalf("error = %#v", err)
	}
	if !IsNotLoggedIn(coreError(-1, "没登录呢~")) {
		t.Fatal("login failure lost its NotLoggedInError type")
	}
}

func TestStreamParsesNestedMessage(t *testing.T) {
	payload := `{"code":0,"data":{"new_message":{"id":12,"new_id":99,"content":{"value":"@机器人 天气 北京"},"create_time":1700000000,"sender":{"value":"wxid_sender"},"receiver":{"value":"room@chatroom"},"type":1,"remind":"wxid_bot"}}}`
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(writer, "data: %s\n\n", payload)
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	var messages []Incoming
	if err := client.StreamMessages(context.Background(), func(value Incoming) {
		messages = append(messages, value)
	}); err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 {
		t.Fatalf("expected one message, got %d", len(messages))
	}
	if messages[0].CoreKey != "99" || messages[0].ChatType != "group" ||
		messages[0].RoomID != "room@chatroom" || messages[0].Body != "@机器人 天气 北京" {
		t.Fatalf("unexpected message: %#v", messages[0])
	}
}

func TestSendRequestShape(t *testing.T) {
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("missing bearer token")
		}
		_ = json.NewDecoder(request.Body).Decode(&received)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":{"id":7,"new_id":8,"client_id":"9","create_time":1700000000}}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "secret", server.Client(), server.Client())
	receipt, err := client.SendText(context.Background(), "room@chatroom", "hello", []string{"wxid_a"})
	if err != nil {
		t.Fatal(err)
	}
	if received["receiver"] != "room@chatroom" || received["content"] != "hello" ||
		received["remind"] != "wxid_a" || len(received) != 3 {
		t.Fatalf("unexpected send payload: %#v", received)
	}
	if receipt.NewID != 8 || receipt.ClientID != "9" || receipt.CreatedAt.IsZero() {
		t.Fatalf("unexpected receipt: %#v", receipt)
	}
}

func TestLoginStatusFlexible(t *testing.T) {
	cases := []struct {
		body   string
		online bool
		user   string
	}{
		{`{"code":0,"data":"online"}`, true, ""},
		{`{"code":0,"data":{"logged_in":true,"username":"wxid_a","nickname":"机器人"}}`, true, "wxid_a"},
		{`{"code":0,"data":{"status":"未登录"}}`, false, ""},
	}
	for _, test := range cases {
		status := parseLoginStatus([]byte(test.body))
		if status.Account.Online != test.online || status.Account.Username != test.user {
			t.Fatalf("unexpected status for %s: %#v", test.body, status)
		}
	}
}

func TestEventStreamMultiline(t *testing.T) {
	input := "event: message\n" +
		"data: {\"code\":0,\"data\":{\"new_message\":\n" +
		"data: {\"id\":1,\"content\":\"hi\",\"create_time\":1700000000}}}\n\n"
	var seen int
	err := readEventStream(strings.NewReader(input), 1<<20, func(payload []byte) error {
		if err := processSyncPayload(payload, func(Incoming) { seen++ }); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen != 1 {
		t.Fatalf("expected one message, got %d", seen)
	}
}

func TestTimeoutIsNotRetried(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		attempts++
		time.Sleep(80 * time.Millisecond)
		_, _ = writer.Write([]byte(`{"code":0,"data":{}}`))
	}))
	defer server.Close()
	httpClient := &http.Client{Timeout: 20 * time.Millisecond}
	client := NewClientWithHTTP(server.URL, "token", httpClient, httpClient)
	_, err := client.SendText(context.Background(), "wxid_a", "hello", nil)
	if err == nil {
		t.Fatal("expected timeout")
	}
	if attempts != 1 {
		t.Fatalf("send must not retry, attempts=%d", attempts)
	}
}

func TestQRServiceURLIsUnwrapped(t *testing.T) {
	loginURL := "http://weixin.qq.com/x/abc123"
	wrapped := "https://api.qrtool.cn/?text=" + url.QueryEscape(loginURL)
	if got := unwrapQRServiceURL(wrapped); got != loginURL {
		t.Fatalf("unwrapQRServiceURL() = %q, want %q", got, loginURL)
	}
	if got := unwrapQRServiceURL(loginURL); got != loginURL {
		t.Fatalf("plain login URL changed: %q", got)
	}
	sameHost := "https://weixin.qq.com/?text=" + url.QueryEscape(loginURL)
	if got := unwrapQRServiceURL(sameHost); got != sameHost {
		t.Fatalf("same-host URL must not be unwrapped: %q", got)
	}
}

func TestDecodeQRCodeUnwrapsLoginURL(t *testing.T) {
	loginURL := "http://weixin.qq.com/x/abc123"
	payload := []byte("https://api.qrtool.cn/?text=" + loginURL)
	code, err := decodeQRCode(payload)
	if err != nil {
		t.Fatal(err)
	}
	if code.Text != loginURL {
		t.Fatalf("QR text = %q, want %q", code.Text, loginURL)
	}
	if len(code.Image) == 0 {
		t.Fatal("QR image is empty")
	}
}

func TestDecodeLoginQRPayloadUnwrapsLoginURL(t *testing.T) {
	loginURL := "http://weixin.qq.com/x/abc123"
	payload := []byte(`{"code":0,"data":{"data":"https://api.qrtool.cn/?text=` + loginURL + `"}}`)
	code, err := decodeLoginQRPayload(payload)
	if err != nil {
		t.Fatal(err)
	}
	if code.Text != loginURL {
		t.Fatalf("QR text = %q, want %q", code.Text, loginURL)
	}
}

func TestLoginQRCodeReadsStreamingEventWithoutEOF(t *testing.T) {
	loginURL := "http://weixin.qq.com/x/stream1"
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(writer, "event: qrcode\ndata: https://api.qrtool.cn/?text=%s\n", loginURL)
		writer.(http.Flusher).Flush()
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	start := time.Now()
	code, err := client.LoginQRCode(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("LoginQRCode waited %s for a streaming event", elapsed)
	}
	if code.Text != loginURL {
		t.Fatalf("QR text = %q, want %q", code.Text, loginURL)
	}
	if len(code.Image) == 0 {
		t.Fatal("QR image is empty")
	}
}

func TestStreamLoginKeepsStreamOpen(t *testing.T) {
	loginURL := "http://weixin.qq.com/x/stream2"
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(writer, "event: qrcode\ndata: https://api.qrtool.cn/?text=%s\n\n", loginURL)
		writer.(http.Flusher).Flush()
		<-release
	}))
	defer func() {
		close(release)
		server.Close()
	}()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan LoginEvent, 4)
	done := make(chan error, 1)
	go func() {
		done <- client.StreamLogin(ctx, func(event LoginEvent) { events <- event })
	}()
	select {
	case event := <-events:
		if event.Event != "qrcode" || event.QRCode.Text != loginURL {
			t.Fatalf("unexpected login event: %#v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("login stream did not deliver the QR event")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("login stream did not stop after cancellation")
	}
}

func TestParseGroupMessageStripsSenderPrefix(t *testing.T) {
	raw := []byte(`{"id":1,"new_id":2,"content":{"value":"wxid_sender:\n@机器人 echo 你好"},"sender":{"username":"wxid_sender"},"receiver":{"username":"123@chatroom"},"type":1,"create_time":1700000000}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.Body != "@机器人 echo 你好" {
		t.Fatalf("Body = %q", message.Body)
	}
	if message.SenderID != "wxid_sender" || message.ChatType != "group" || message.RoomID != "123@chatroom" {
		t.Fatalf("unexpected message: %#v", message)
	}
}

func TestParseGroupMessageUsesPrefixAsSender(t *testing.T) {
	raw := []byte(`{"id":3,"new_id":4,"content":{"value":"wxid_only:\n/help"},"receiver":{"username":"123@chatroom"},"type":1,"create_time":1700000000}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.Body != "/help" || message.SenderID != "wxid_only" {
		t.Fatalf("unexpected message: %#v", message)
	}
}

func TestParseGroupMessageKeepsOrdinaryColonText(t *testing.T) {
	raw := []byte(`{"id":5,"new_id":6,"content":{"value":"注意: 你好"},"receiver":{"username":"123@chatroom"},"type":1,"create_time":1700000000}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.Body != "注意: 你好" {
		t.Fatalf("Body = %q", message.Body)
	}
}

func TestParseGroupMessageUsesBridgePrefixAsSenderNameOnly(t *testing.T) {
	raw := []byte(`{"id":15,"new_id":16,"content":{"value":"qq_10580:\n好的"},"receiver":{"username":"123@chatroom"},"type":1,"create_time":1700000000}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.Body != "好的" {
		t.Fatalf("Body = %q", message.Body)
	}
	if message.SenderName != "qq_10580" {
		t.Fatalf("SenderName = %q", message.SenderName)
	}
	if message.SenderID != "" {
		t.Fatalf("bridge name must not become an identity: %#v", message)
	}
}

func TestSplitSenderPrefixKeepsAliasWithoutDigits(t *testing.T) {
	// Core sometimes names the room instead of the author and writes the
	// account alias in front of the content. Aliases like qmqking have no
	// digit, so the bridge heuristic would not strip them on its own; the host
	// resolves the candidate against the room roster instead.
	rest, candidate, ok := SplitSenderPrefix("qmqking:\n@机器人 你好")
	if !ok || candidate != "qmqking" || rest != "@机器人 你好" {
		t.Fatalf("SplitSenderPrefix = %q, %q, %v", rest, candidate, ok)
	}
}

func TestParseGroupMessageUsesRoomName(t *testing.T) {
	raw := []byte(`{"id":11,"new_id":12,"content":{"value":"你好"},"sender":{"username":"wxid_s"},"receiver":{"username":"123@chatroom"},"room_name":"测试群","type":1,"create_time":1700000000}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.RoomID != "123@chatroom" || message.RoomName != "测试群" {
		t.Fatalf("unexpected room fields: %#v", message)
	}
}

func TestParseGroupMessageFallsBackToReceiverName(t *testing.T) {
	raw := []byte(`{"id":13,"new_id":14,"content":{"value":"你好"},"sender":{"username":"wxid_s"},"receiver":{"username":"123@chatroom"},"receiver_name":"备用群名","type":1,"create_time":1700000000}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.RoomName != "备用群名" {
		t.Fatalf("RoomName = %q", message.RoomName)
	}
}

func TestDecodeBufferAcceptsNumberForms(t *testing.T) {
	cases := []string{`[1,2,255]`, `[1.0,2.0,255.0]`, `[1e0,2e0,255e0]`}
	for _, raw := range cases {
		data, err := decodeBuffer(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		if len(data) != 3 || data[0] != 1 || data[1] != 2 || data[2] != 255 {
			t.Fatalf("decode %s = %v", raw, data)
		}
	}
	base64Data, err := decodeBuffer(json.RawMessage(`"AQI="`))
	if err != nil || len(base64Data) != 2 || base64Data[0] != 1 || base64Data[1] != 2 {
		t.Fatalf("base64 decode = %v, %v", base64Data, err)
	}
	for _, raw := range []string{`[256]`, `[-1]`, `[1.5]`, `["x"]`} {
		if _, err := decodeBuffer(json.RawMessage(raw)); err == nil {
			t.Fatalf("decode %s should fail", raw)
		}
	}
}

func TestParseIncomingAppMsgTitle(t *testing.T) {
	raw := []byte(`{"id":7,"new_id":8,"type":49,"create_time":1700000000,` +
		`"content":"<?xml version=\"1.0\"?><msg><appmsg><title>@bot 史官 记录 风景</title><action>view</action><type>57</type>` +
		`<refermsg><type>3</type><content>&lt;msg&gt;&lt;img cdnbigimgurl=\"https://cdn.example.com/a.jpg\"/&gt;&lt;/msg&gt;</content></refermsg></appmsg></msg>",` +
		`"receiver":{"username":"123@chatroom"},"sender":{"username":"wxid_x"}}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.Body != "@bot 史官 记录 风景" {
		t.Fatalf("Body = %q", message.Body)
	}
	if !strings.Contains(message.RawJSON, "refermsg") {
		t.Fatal("raw payload must keep the quote")
	}
}

func TestParseIncomingQuoteReplySender(t *testing.T) {
	// Core sends quote replies as appmsg XML without a top-level quote field.
	// The quoted wxid only exists in <refermsg><chatusr>, and the router needs
	// it to wake the bot when its own message is quoted.
	raw := []byte(`{"id":7,"new_id":8,"type":49,"create_time":1700000000,` +
		`"content":"wxid_member:\n<?xml version=\"1.0\"?><msg><appmsg><title>这算带节奏吗</title><type>57</type>` +
		`<refermsg><type>1</type><chatusr>wxid_bot</chatusr><fromusr>123@chatroom</fromusr>` +
		`<content>我的看法是……</content></refermsg></appmsg></msg>",` +
		`"receiver":{"value":"wxid_bot"},"sender":{"value":"123@chatroom"}}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if message.Body != "这算带节奏吗" {
		t.Fatalf("Body = %q", message.Body)
	}
	if message.QuoteSenderID != "wxid_bot" {
		t.Fatalf("QuoteSenderID = %q", message.QuoteSenderID)
	}
	if message.QuoteText != "我的看法是……" {
		t.Fatalf("QuoteText = %q", message.QuoteText)
	}
	if !message.QuotedBotFor(Account{Username: "wxid_bot"}) {
		t.Fatal("quoting the bot's own message must count as addressing it")
	}
	if message.QuotedBotFor(Account{Username: "wxid_member"}) {
		t.Fatal("a quote of someone else must not report as quoting the bot")
	}
}

func TestParseIncomingImageKeepsXMLBody(t *testing.T) {
	raw := []byte(`{"id":9,"new_id":10,"type":3,"create_time":1700000000,` +
		`"content":"<msg><img cdnbigimgurl=\"https://cdn.example.com/b.jpg\"/></msg>",` +
		`"receiver":{"username":"wxid_y"},"sender":{"username":"wxid_x"}}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(message.Body, "<msg><img") {
		t.Fatalf("Body = %q", message.Body)
	}
}

func TestParseIncomingReadsAtUserList(t *testing.T) {
	// Core may leave remind empty and only mark the mention in <atuserlist>.
	raw := []byte(`{"id":3994,"new_id":3995,"type":49,"create_time":1700000000,` +
		`"content":{"value":"wxid_sender:\n@机器人 史官 记录 风景"},` +
		`"source":"<msgsource><atuserlist>wxid_bot1, wxid_bot2</atuserlist><silence>1</silence></msgsource>",` +
		`"receiver":{"username":"123@chatroom"},"sender":{"username":"123@chatroom"}}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if len(message.Remind) != 2 || message.Remind[0] != "wxid_bot1" || message.Remind[1] != "wxid_bot2" {
		t.Fatalf("Remind = %#v", message.Remind)
	}
	if !message.MentionedFor(Account{Username: "wxid_bot1"}) {
		t.Fatal("atuserlist wxid must count as a mention")
	}
}

func TestParseIncomingAtUserListCDATA(t *testing.T) {
	raw := []byte(`{"id":10,"new_id":11,"type":1,"create_time":1700000000,` +
		`"content":{"value":"wxid_sender:\n@机器人 /help"},` +
		`"source":"<msgsource><atuserlist><![CDATA[wxid_bot1]]></atuserlist></msgsource>",` +
		`"receiver":{"username":"123@chatroom"},"sender":{"username":"wxid_sender"}}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if len(message.Remind) != 1 || message.Remind[0] != "wxid_bot1" {
		t.Fatalf("Remind = %#v", message.Remind)
	}
}

func TestParseIncomingPrefersRemind(t *testing.T) {
	raw := []byte(`{"id":12,"new_id":13,"type":1,"create_time":1700000000,` +
		`"content":{"value":"wxid_sender:\nhi"},"remind":"wxid_from_remind",` +
		`"source":"<msgsource><atuserlist>wxid_from_source</atuserlist></msgsource>",` +
		`"receiver":{"username":"123@chatroom"},"sender":{"username":"wxid_sender"}}`)
	var value map[string]any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	message, err := parseIncoming(value)
	if err != nil {
		t.Fatal(err)
	}
	if len(message.Remind) != 1 || message.Remind[0] != "wxid_from_remind" {
		t.Fatalf("Remind = %#v", message.Remind)
	}
}

func TestDownloadCDNImage(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/api/cdn/download/image" {
			t.Errorf("request = %s %s", request.Method, request.URL.Path)
		}
		query := request.URL.Query()
		if query.Get("id") != "305f0201" || query.Get("key") != "00112233" {
			t.Errorf("query = %v", query)
		}
		if query.Has("size") {
			t.Errorf("size must be omitted: %v", query)
		}
		writer.Header().Set("Content-Type", "image/jpeg")
		_, _ = writer.Write(jpeg)
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	data, contentType, err := client.DownloadCDNImage(context.Background(), "305f0201", "00112233")
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	if !bytes.Equal(data, jpeg) || contentType != "image/jpeg" {
		t.Fatalf("data = %x, content type = %q", data, contentType)
	}
}

func TestDownloadCDNImageReportsEnvelope(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":-1,"message":"key必须是一个有效的十六进制"}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	_, _, err := client.DownloadCDNImage(context.Background(), "id", "bad")
	if err == nil || !strings.Contains(err.Error(), "十六进制") {
		t.Fatalf("err = %v", err)
	}
}

func TestContactProfilesParsesBatchResponse(t *testing.T) {
	var path string
	var body []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		path = request.URL.Path
		_ = json.NewDecoder(request.Body).Decode(&body)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":{"contact_count":2,"contact_list":[` +
			`{"username":{"value":"wxid_a"},"nickname":{"value":"昵称A"},"remark":{"value":"备注A"}},` +
			`{"username":{"value":"wxid_b"},"nickname":{"value":"昵称B"},"remark":{}}]}}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	profiles, err := client.ContactProfiles(context.Background(), []string{"wxid_a", "wxid_b"})
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/contact/detail" {
		t.Fatalf("path = %q", path)
	}
	if len(body) != 2 || body[0] != "wxid_a" {
		t.Fatalf("body = %#v", body)
	}
	if len(profiles) != 2 || profiles[0].Username != "wxid_a" || profiles[0].Nickname != "昵称A" ||
		profiles[0].Remark != "备注A" || profiles[1].Nickname != "昵称B" || profiles[1].Remark != "" {
		t.Fatalf("profiles = %#v", profiles)
	}
}

func TestContactListParsesIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path != "/api/contact" {
			t.Errorf("path = %q", request.URL.Path)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":["wxid_a","123@chatroom"]}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	ids, err := client.ContactList(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "wxid_a" || ids[1] != "123@chatroom" {
		t.Fatalf("ids = %#v", ids)
	}
}

func TestChatroomMembersParsesNames(t *testing.T) {
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		path = request.URL.Path
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":{"chatroom":"123@chatroom","result":{"count":1,"list":[` +
			`{"username":"wxid_a","nickname":"昵称A","display_name":"群名片A"}]}}}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	members, err := client.ChatroomMembers(context.Background(), "123@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/chatroom/members/123@chatroom" {
		t.Fatalf("path = %q", path)
	}
	if len(members) != 1 || members[0].Username != "wxid_a" ||
		members[0].Nickname != "昵称A" || members[0].DisplayName != "群名片A" {
		t.Fatalf("members = %#v", members)
	}
}

func TestSendQuoteRequestShape(t *testing.T) {
	var path string
	var received map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		path = request.URL.Path
		_ = json.NewDecoder(request.Body).Decode(&received)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":{"list":[{"id":7,"new_id":8,"client_id":"9","create_time":1700000000}]}}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "secret", server.Client(), server.Client())
	refer := QuoteRefer{
		Type: 49, NewID: 123, FromUser: "wxid_user",
		DisplayName: "张三", Content: "原文",
	}
	receipt, err := client.SendQuote(context.Background(), "room@chatroom", "已提交审批记录 #1", refer)
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/message/quote" {
		t.Fatalf("path = %q", path)
	}
	if received["receiver"] != "room@chatroom" || received["content"] != "已提交审批记录 #1" {
		t.Fatalf("payload = %#v", received)
	}
	if received["refer_id"] != float64(123) {
		t.Fatalf("refer_id = %#v, want the quoted new_id", received["refer_id"])
	}
	if _, nested := received["refer"]; nested {
		t.Fatalf("Core 1.0.0 rejects the old nested refer block: %#v", received)
	}
	if receipt.NewID != 8 || receipt.ClientID != "9" || receipt.CreatedAt.IsZero() {
		t.Fatalf("receipt = %#v", receipt)
	}
}

func TestReferForBuildsReferFromIncoming(t *testing.T) {
	message := Incoming{
		CoreID: "12", CoreNewID: "99", Body: "史官 记录 风景", MessageType: "1",
		Timestamp: time.Unix(1700000000, 0), ChatType: "group", RoomID: "room@chatroom",
		SenderID: "wxid_user", SenderName: "",
		RawJSON: `{"content":{"value":"史官 记录 风景"},"create_time":1700000000,"id":12,"new_id":99,` +
			`"sender":{"value":"wxid_user"},"source":"<msgsource><signature>s</signature></msgsource>","type":1}`,
	}
	refer := ReferFor(message)
	if refer.Type != 1 || refer.NewID != 99 {
		t.Fatalf("refer = %#v", refer)
	}
	if refer.FromUser != "wxid_user" || refer.DisplayName != "wxid_user" {
		t.Fatalf("refer users = %#v", refer)
	}
	if refer.Content != "史官 记录 风景" {
		t.Fatalf("refer content = %#v", refer)
	}
}

func TestReferForFallsBackWithoutRawJSON(t *testing.T) {
	message := Incoming{
		CoreID: "12", Body: "你好", MessageType: "app",
		Timestamp: time.Unix(1700000000, 0), SenderID: "wxid_peer", SenderName: "李四",
	}
	refer := ReferFor(message)
	if refer.NewID != 12 || refer.Type != 49 {
		t.Fatalf("refer = %#v", refer)
	}
	if refer.FromUser != "wxid_peer" || refer.DisplayName != "李四" || refer.Content != "你好" {
		t.Fatalf("refer = %#v", refer)
	}
}

func TestMentionedForUsesRemindWxidOnly(t *testing.T) {
	account := Account{Username: "wxid_bot", Nickname: "机器人"}
	if !(Incoming{RoomID: "room@chatroom", Body: "hi", Remind: []string{"wxid_bot"}}).MentionedFor(account) {
		t.Fatal("Remind wxid must count as a mention")
	}
	if (Incoming{RoomID: "room@chatroom", Body: "@机器人 hi", Remind: []string{"wxid_other"}}).MentionedFor(account) {
		t.Fatal("text containing the bot name must not count as a mention")
	}
	if (Incoming{RoomID: "room@chatroom", Body: "机器人 hi"}).MentionedFor(account) {
		t.Fatal("bare nickname in text must not count as a mention")
	}
	if !(Incoming{RoomID: "", SenderID: "wxid_friend", Body: "hi"}).MentionedFor(account) {
		t.Fatal("private chat counts as addressed")
	}
}
