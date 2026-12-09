package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/blobstore"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/sdk/channel"
)

// newMediaServer returns a test server with a real blobstore, plus the media
// directory so a test can plant a file outside it.
func newMediaServer(t *testing.T) (*Server, string) {
	t.Helper()
	server := newTestServer(t)
	dir := t.TempDir()
	media, err := blobstore.New(filepath.Join(dir, "media"), 1<<20, 8<<20)
	if err != nil {
		t.Fatal(err)
	}
	server.SetMediaStore(media)
	return server, dir
}

func putBlob(t *testing.T, server *Server, data string, meta channel.BlobMeta) channel.Blob {
	t.Helper()
	store, ok := server.media.(*blobstore.Store)
	if !ok {
		t.Fatalf("media store is %T", server.media)
	}
	blob, err := store.Put(context.Background(), []byte(data), meta)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

// messageForTest builds one inbound message row with the given segments JSON.
func messageForTest(channelID, externalID, segmentsJSON string) domain.Message {
	return domain.Message{
		ChannelID: channelID, ExternalID: externalID,
		ConversationID: "conv-1", ChatType: domain.ChatPrivate,
		SenderID: "wxid_sender", SenderName: "张三",
		Direction: domain.DirectionInbound, MessageType: "image",
		Body: "[图片]", SegmentsJSON: segmentsJSON, Timestamp: time.Now(),
	}
}

func TestMediaRequiresLogin(t *testing.T) {
	server, _ := newMediaServer(t)
	blob := putBlob(t, server, "bytes", channel.BlobMeta{Name: "a.txt", MIME: "text/plain"})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/media/"+blob.ID, nil))
	if recorder.Code != http.StatusSeeOther || recorder.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous status = %d location = %q", recorder.Code, recorder.Header().Get("Location"))
	}
	if strings.Contains(recorder.Body.String(), "bytes") {
		t.Fatal("anonymous request received blob bytes")
	}
}

func TestMediaServesBytesWithBlobContentType(t *testing.T) {
	server, _ := newMediaServer(t)
	blob := putBlob(t, server, "\x89PNG payload", channel.BlobMeta{Name: "photo.png", MIME: "image/png"})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/media/"+blob.ID))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if body := recorder.Body.String(); body != "\x89PNG payload" {
		t.Fatalf("body = %q", body)
	}
	if got := recorder.Header().Get("Content-Type"); got != "image/png" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	disposition := recorder.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disposition, "attachment") || !strings.Contains(disposition, "photo.png") {
		t.Fatalf("Content-Disposition = %q", disposition)
	}
}

func TestMediaInlinePreviewOnlyForImages(t *testing.T) {
	server, _ := newMediaServer(t)
	image := putBlob(t, server, "png", channel.BlobMeta{Name: "photo.png", MIME: "image/png"})
	page := putBlob(t, server, "<script>alert(1)</script>", channel.BlobMeta{Name: "evil.html", MIME: "text/html"})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/media/"+image.ID+"?inline=1"))
	if disposition := recorder.Header().Get("Content-Disposition"); !strings.HasPrefix(disposition, "inline") {
		t.Fatalf("image inline disposition = %q", disposition)
	}

	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/media/"+page.ID+"?inline=1"))
	if disposition := recorder.Header().Get("Content-Disposition"); !strings.HasPrefix(disposition, "attachment") {
		t.Fatalf("html must download, disposition = %q", disposition)
	}
}

func TestMediaSanitisesFilenameInHeader(t *testing.T) {
	server, _ := newMediaServer(t)
	blob := putBlob(t, server, "x", channel.BlobMeta{
		Name: "evil\"; name=injected\r\nX-Injected: yes\r\n.txt", MIME: "text/plain",
	})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/media/"+blob.ID))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	disposition := recorder.Header().Get("Content-Disposition")
	if strings.ContainsAny(disposition, "\r\n") {
		t.Fatalf("Content-Disposition contains a line break: %q", disposition)
	}
	if recorder.Header().Get("X-Injected") != "" {
		t.Fatal("filename injected an extra header")
	}
}

func TestMediaUnknownBlobIsNotFound(t *testing.T) {
	server, _ := newMediaServer(t)
	for _, target := range []string{
		"/media/blob_00000000000000000000000000000000",
		"/media/blob_nothex",
		"/media/whatever",
	} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, target))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d", target, recorder.Code)
		}
	}
}

func TestMediaRejectsPathTraversal(t *testing.T) {
	server, dir := newMediaServer(t)
	secret := filepath.Join(dir, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{
		"/media/..%2f..%2fsecret.txt",
		"/media/..%2Fsecret.txt",
		"/media/blob_../../secret.txt",
		"/media/%2e%2e%2f%2e%2e%2fsecret.txt",
		"/media/blob_0123456789abcdef0123456789abcdef/../../secret.txt",
	} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, target))
		if recorder.Code == http.StatusOK {
			t.Fatalf("%s status = %d body = %q", target, recorder.Code, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), "top secret") {
			t.Fatalf("%s leaked a file outside the media directory", target)
		}
		// Even if net/http normalises the path into a redirect, the target must
		// still not serve the planted file.
		if location := recorder.Header().Get("Location"); location != "" {
			followed := httptest.NewRecorder()
			server.Handler().ServeHTTP(followed, authenticatedRequest(t, location))
			if strings.Contains(followed.Body.String(), "top secret") {
				t.Fatalf("%s redirected to a readable path %q", target, location)
			}
		}
	}

	// A syntactically valid but unknown id must not read the directory either.
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/media/blob_0123456789abcdef0123456789abcdef"))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unknown blob status = %d", recorder.Code)
	}
}

func TestMessageMediaParsesBlobSegments(t *testing.T) {
	views := messageMedia(`[{"Type":"text","Text":"hi"},` +
		`{"Type":"image","Media":{"Source":"blob","BlobID":"blob_0123456789abcdef0123456789abcdef","Name":"a.jpg","MIME":"image/jpeg","Size":2048}},` +
		`{"Type":"file","Media":{"Source":"blob","BlobID":"blob_fedcba9876543210fedcba9876543210","Name":"b.pdf","MIME":"application/pdf","Size":1048576}},` +
		`{"Type":"image","Media":{"Source":"url","URL":"https://example.invalid/a.png"}}]`)
	if len(views) != 2 {
		t.Fatalf("views = %#v", views)
	}
	if !views[0].IsImage || views[0].Name != "a.jpg" || views[0].SizeText != "2.0 KB" {
		t.Fatalf("first view = %#v", views[0])
	}
	if views[0].URL != "/media/blob_0123456789abcdef0123456789abcdef" ||
		views[0].InlineURL != "/media/blob_0123456789abcdef0123456789abcdef?inline=1" {
		t.Fatalf("first view urls = %q %q", views[0].URL, views[0].InlineURL)
	}
	if views[1].IsImage || views[1].SizeText != "1.0 MB" {
		t.Fatalf("second view = %#v", views[1])
	}

	if messageMedia("") != nil {
		t.Fatal("empty segments must yield no media")
	}
	if messageMedia("{not json") != nil {
		t.Fatal("unparsable segments must yield no media")
	}
	if messageMedia(`[{"Type":"image","Media":{"Source":"blob","BlobID":"../../etc/passwd"}}]`) != nil {
		t.Fatal("an invalid blob id must be skipped")
	}
}

func TestMessagesPageRendersMediaLinks(t *testing.T) {
	server := newTestServer(t)
	segments := `[{"Type":"image","Media":{"Source":"blob","BlobID":"blob_0123456789abcdef0123456789abcdef","Name":"a.jpg","MIME":"image/jpeg","Size":2048}}]`
	if _, _, err := server.store.SaveMessage(t.Context(), messageForTest("wechat:a", "m1", segments)); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`href="/media/blob_0123456789abcdef0123456789abcdef"`,
		`data-media-toggle="blob_0123456789abcdef0123456789abcdef"`,
		`data-media-full="blob_0123456789abcdef0123456789abcdef"`,
		"a.jpg", "image/jpeg", "2.0 KB", "/assets/media.js", "/assets/combo.js",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("messages page missing %q", want)
		}
	}
}

// The panel search box shares the plugin query path, so a match in ai_text (the
// readable form of a non-text message) must appear even when the raw body has
// no such text.
func TestMessagesPageSearchesAIText(t *testing.T) {
	server := newTestServer(t)
	message := messageForTest("wechat:a", "m-ai-text", "[]")
	message.MessageType = "image"
	message.Body = `<msg><img aeskey="secret"/></msg>`
	message.AIText = "周会纪要图片说明"
	if _, _, err := server.store.SaveMessage(t.Context(), message); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder,
		authenticatedRequest(t, "/messages?q="+url.QueryEscape("周会纪要")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, "aeskey") {
		t.Fatal("messages page did not return the row matched through ai_text")
	}
}

// An empty result set has pageCount 0; the pager must disappear rather than
// render "第 1 / 0 页".
func TestMessagesPageHidesPagerWhenNoResults(t *testing.T) {
	server := newTestServer(t)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if strings.Contains(body, `class="pager"`) || strings.Contains(body, "第 ") {
		t.Fatal("empty result page rendered a pager")
	}
}

// A free-text filter has no matching option, so the server must hand the
// active value to combo.js; otherwise the next query would silently drop it.
func TestMessagesPageComboKeepsFreeTextFilter(t *testing.T) {
	server := newTestServer(t)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages?conversation=%E5%AE%A2%E6%9C%8D&sender=wxid_bob"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`data-combo data-free="true" data-value="客服"`,
		`data-combo data-free="true" data-value="wxid_bob"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("messages page missing %q", want)
		}
	}
}

func TestMessagesPageShowsRecalledState(t *testing.T) {
	server := newTestServer(t)
	message := messageForTest("wechat:a", "m1", "[]")
	message.Body = "原始内容"
	message.Recalled = true
	message.RecalledAt = time.Now()
	message.RecalledBy = "wechat:a/wxid_operator"
	if _, _, err := server.store.SaveMessage(t.Context(), message); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	// The strike-through moved from an inline style to the .recalled class.
	for _, want := range []string{"已撤回", "wechat:a/wxid_operator", "原始内容", "clamp recalled"} {
		if !strings.Contains(body, want) {
			t.Fatalf("messages page missing %q", want)
		}
	}
}

func TestMessagesPageSurvivesBrokenSegmentsJSON(t *testing.T) {
	server := newTestServer(t)
	if _, _, err := server.store.SaveMessage(t.Context(), messageForTest("wechat:a", "m1", "{broken")); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/messages"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "消息") {
		t.Fatal("messages page did not render")
	}
}

func TestLogsPageRenders(t *testing.T) {
	server := newTestServer(t)

	anonymous := httptest.NewRecorder()
	server.Handler().ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/logs", nil))
	if anonymous.Code != http.StatusSeeOther || anonymous.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous status = %d location = %q", anonymous.Code, anonymous.Header().Get("Location"))
	}

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/logs"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		"日志", "全部级别", "data-log-view", "data-log-search", "data-log-tabs",
		"data-log-tab", "/assets/logs.js", `href="/logs"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("logs page missing %q", want)
		}
	}
}

// Every authenticated page carries the bottom log sheet: the fab, the sheet,
// its source tabs and the close control. The card links that jump into a
// source tab rely on the same markup.
func TestAuthenticatedPagesCarryLogSheetTabs(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterController(&fakeAdapterController{
		installed: []AdapterInstallView{{ID: "wechat", DisplayName: "微信适配器", Version: "1.2.3"}},
		runner:    true,
	})
	server.SetPluginController(&fakePluginController{
		installed: []PluginInstallView{{ID: "echo", DisplayName: "回声机器人", Version: "2.0.0"}},
	})
	for _, path := range []string{"/", "/messages", "/adapters", "/plugins", "/access", "/audit", "/logs", "/data"} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, path))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, recorder.Code)
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`data-log-open`, `data-log-sheet`, `data-log-tabs`,
			`data-log-tab="host"`, `data-log-tab="adapter:wechat"`, `data-log-tab="plugin:echo"`,
			`data-log-close`, "/assets/logs.js",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("%s is missing the log sheet control %q", path, want)
			}
		}
	}
}

func TestDataPageOffersPresetQueries(t *testing.T) {
	server := newTestServer(t)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/data"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{"常用查询", "最近 100 条消息", "各渠道消息数", "审计最近 50 条", "data-sql-preset"} {
		if !strings.Contains(body, want) {
			t.Fatalf("data page missing %q", want)
		}
	}
	if len(dataPresets) == 0 {
		t.Fatal("no preset queries defined")
	}
	for _, preset := range dataPresets {
		if !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(preset.SQL)), "SELECT") {
			t.Fatalf("preset %q is not a read-only SELECT: %s", preset.Label, preset.SQL)
		}
	}
}

func TestStatusAPICarriesPendingPermissions(t *testing.T) {
	server := newTestServer(t)
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", AccessMode: "blacklist", PendingPermissions: 2}}
	})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/api/status"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{`"host"`, `"adapterProcesses"`, `"plugins"`, `"counts"`, `"pendingPermissions":2`} {
		if !strings.Contains(body, want) {
			t.Fatalf("/api/status missing %q in %s", want, body)
		}
	}
}

// The status API is the polling view of the panel; it must merge installation
// records the same way the adapters and plugins pages do.
func TestStatusAPIMergesInstallationRecords(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterController(&fakeAdapterController{
		installed: []AdapterInstallView{{ID: "wechat", Version: "1.2.3"}},
		runner:    true,
	})
	server.SetPluginController(&fakePluginController{
		installed: []PluginInstallView{{ID: "echo", Version: "2.0.0"}},
	})
	server.SetAdapterSource(func() []AdapterProcessView {
		return []AdapterProcessView{{ID: "wechat", Version: "1.2.3"}}
	})
	server.SetPluginSource(func() []PluginView {
		return []PluginView{{ID: "echo", Version: "2.0.0"}}
	})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/api/status"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload struct {
		AdapterProcesses []AdapterProcessView `json:"adapterProcesses"`
		Plugins          []PluginView         `json:"plugins"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.AdapterProcesses) != 1 || len(payload.Plugins) != 1 {
		t.Fatalf("payload = %s", recorder.Body.String())
	}
	adapter := payload.AdapterProcesses[0]
	if !adapter.Installed || !adapter.Managed || adapter.InstalledVersion != "1.2.3" || adapter.CanStart {
		t.Fatalf("adapter installation state = %+v", adapter)
	}
	plugin := payload.Plugins[0]
	if !plugin.Installed || !plugin.Managed || plugin.InstalledVersion != "2.0.0" || plugin.CanStart {
		t.Fatalf("plugin installation state = %+v", plugin)
	}
}

func TestStatusPagesLoadPollingScript(t *testing.T) {
	server := newTestServer(t)
	for _, path := range []string{"/", "/adapters", "/plugins"} {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, authenticatedRequest(t, path))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, recorder.Code)
		}
		body := recorder.Body.String()
		if !strings.Contains(body, "/assets/status-poll.js") || !strings.Contains(body, "data-status-region") {
			t.Fatalf("%s is not wired for status polling", path)
		}
	}
}
