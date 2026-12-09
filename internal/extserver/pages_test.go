package extserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func TestRegistrationAdvertisesPagesV1ToPluginsOnly(t *testing.T) {
	f := newFixture(t, time.Second)
	plugin := f.register(t, pluginManifest("board", "board"))
	if !plugin.HasFeature(protocol.FeaturePagesV1) {
		t.Fatalf("plugin features = %v", plugin.Features())
	}
	adapter := f.register(t, testManifest("wechat", "wechat:default"))
	if adapter.HasFeature(protocol.FeaturePagesV1) {
		t.Fatalf("adapter features = %v", adapter.Features())
	}
}

func TestPagesUpdateReplacesAndReturnsAccepted(t *testing.T) {
	var calls int
	var got []protocol.PageDescriptor
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.Pages = func(_ context.Context, session PluginSession, pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
			calls++
			if session.ExtensionID() != "board" {
				t.Errorf("session = %q", session.ExtensionID())
			}
			got = pages
			return pages, nil
		}
	})
	session := f.register(t, pluginManifest("board", "board"))
	pages := []protocol.PageDescriptor{{ID: "board", Title: "看板", URL: "http://127.0.0.1:18601/"}}
	status, body := postPages(t, f, session.Token, pages)
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if calls != 1 || len(got) != 1 || got[0].ID != "board" {
		t.Fatalf("calls=%d got=%+v", calls, got)
	}
	var ack protocol.PagesUpdateResponse
	if err := json.Unmarshal(body, &ack); err != nil {
		t.Fatal(err)
	}
	if len(ack.Pages) != 1 || ack.Pages[0].Title != "看板" {
		t.Fatalf("ack = %+v", ack)
	}
}

func TestPagesUpdateRejectsInvalidSessionAndBatch(t *testing.T) {
	var calls int
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.Pages = func(_ context.Context, _ PluginSession, pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
			calls++
			return pages, nil
		}
	})
	session := f.register(t, pluginManifest("board", "board"))

	status, _ := postPages(t, f, "wrong-token", []protocol.PageDescriptor{{ID: "a", Title: "x"}})
	if status != http.StatusUnauthorized {
		t.Fatalf("invalid session status = %d", status)
	}
	if calls != 0 {
		t.Fatal("invalid session reached the store")
	}

	status, body := postPages(t, f, session.Token, []protocol.PageDescriptor{
		{ID: "ok", Title: "x"},
		{ID: "BAD", Title: "x", URL: "http://example.com/"},
	})
	if status != http.StatusBadRequest {
		t.Fatalf("invalid batch status = %d body = %s", status, body)
	}
	var rejected protocol.PagesUpdateError
	if err := json.Unmarshal(body, &rejected); err != nil {
		t.Fatal(err)
	}
	if rejected.Error != protocol.PagesUpdateErrorCode || len(rejected.Rejected) != 1 {
		t.Fatalf("rejection = %+v", rejected)
	}
	if rejected.Rejected[0].Index != 1 || rejected.Rejected[0].ID != "BAD" {
		t.Fatalf("rejection = %+v", rejected.Rejected[0])
	}
	if calls != 0 {
		t.Fatal("an invalid batch reached the store")
	}
}

func TestPagesUpdateRejectsHostAddressAndUnknownFields(t *testing.T) {
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.SelfPageAddresses = []string{"127.0.0.1:8090"}
		cfg.Pages = func(_ context.Context, _ PluginSession, pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
			return pages, nil
		}
	})
	session := f.register(t, pluginManifest("board", "board"))

	status, body := postPages(t, f, session.Token, []protocol.PageDescriptor{
		{ID: "panel", Title: "面板", URL: "http://127.0.0.1:8090/plugins"},
	})
	if status != http.StatusBadRequest || !strings.Contains(string(body), "host panel") {
		t.Fatalf("host address status = %d body = %s", status, body)
	}

	raw := `{"pages":[{"id":"a","title":"x","colour":"red"}]}`
	response := doPagesRaw(t, f, session.Token, raw)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d", response.StatusCode)
	}
	_ = response.Body.Close()
}

func TestPagesUpdateRateLimitAndAdapterRejection(t *testing.T) {
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.Pages = func(_ context.Context, _ PluginSession, _ []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
			return nil, fmt.Errorf("%w: too many updates", channel.ErrRateLimited)
		}
	})
	plugin := f.register(t, pluginManifest("board", "board"))
	status, _ := postPages(t, f, plugin.Token, nil)
	if status != http.StatusTooManyRequests {
		t.Fatalf("rate limited status = %d", status)
	}

	adapter := f.register(t, testManifest("wechat", "wechat:default"))
	status, _ = postPages(t, f, adapter.Token, nil)
	if status != http.StatusForbidden {
		t.Fatalf("adapter status = %d", status)
	}
}

func TestPagesDisabledRollsBackFeatureAndEndpoint(t *testing.T) {
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.PagesDisabled = true
		cfg.Pages = func(_ context.Context, _ PluginSession, pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
			return pages, nil
		}
	})
	session := f.register(t, pluginManifest("board", "board"))
	if session.HasFeature(protocol.FeaturePagesV1) {
		t.Fatal("disabled host still advertised pages.v1")
	}
	status, _ := postPages(t, f, session.Token, nil)
	if status != http.StatusNotFound {
		t.Fatalf("disabled endpoint status = %d", status)
	}
}

func TestRegistrationRejectsHostAddressedPage(t *testing.T) {
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.SelfPageAddresses = []string{"127.0.0.1:8090"}
	})
	manifest := pluginManifest("board", "board")
	manifest.Pages = []protocol.PageDescriptor{{ID: "panel", Title: "面板", URL: "http://localhost:8090/"}}
	body, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	response := postJSON(t, f.http.URL+"/v1/register", "bootstrap", body)
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if data, _ := io.ReadAll(response.Body); !strings.Contains(string(data), "host panel") {
		t.Fatalf("body = %s", data)
	}
}

func TestRegistrationRejectsUnknownPageField(t *testing.T) {
	f := newFixture(t, time.Second)
	raw := `{"protocol":"relaybot.ext/v1","kind":"plugin","id":"board","version":"1.0.0",` +
		`"pages":[{"id":"a","title":"x","colour":"red"}]}`
	response := postJSON(t, f.http.URL+"/v1/register", "bootstrap", []byte(raw))
	defer response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", response.StatusCode)
	}
	if data, _ := io.ReadAll(response.Body); !strings.Contains(string(data), "unknown field") {
		t.Fatalf("body = %s", data)
	}
}

func postPages(t *testing.T, f *fixture, token string, pages []protocol.PageDescriptor) (int, []byte) {
	t.Helper()
	if pages == nil {
		pages = []protocol.PageDescriptor{}
	}
	body, err := json.Marshal(protocol.PagesUpdate{Pages: pages})
	if err != nil {
		t.Fatal(err)
	}
	response := postJSON(t, f.http.URL+"/v1/pages", token, body)
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data
}

func doPagesRaw(t *testing.T, f *fixture, token, raw string) *http.Response {
	t.Helper()
	return postJSON(t, f.http.URL+"/v1/pages", token, []byte(raw))
}

func postJSON(t *testing.T, url, token string, body []byte) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}
