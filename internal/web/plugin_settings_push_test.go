package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/sdk/channel"
)

// A plugin can refuse the document it was pushed. The host used to keep it
// anyway, so the panel showed a value the plugin was not running with. Every
// save and clear now restores the previous document when the push fails.

func rejectSettingsPush(server *Server, err error) {
	server.SetSettingsPusher(func(context.Context, string) error { return err })
}

func postClearSetting(t *testing.T, server *Server, name string) *httptest.ResponseRecorder {
	t.Helper()
	body := url.Values{"field": {name}}.Encode()
	request := httptest.NewRequest(http.MethodPost, "/plugins/toolbox/settings/clear", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("pluginId", "toolbox")
	recorder := httptest.NewRecorder()
	server.handlePluginSettingsClear(recorder, request, store.AdminSession{Actor: "admin"})
	return recorder
}

// storedSettingsRaw returns the row exactly as stored, nil when there is none.
func storedSettingsRaw(t *testing.T, server *Server) []byte {
	t.Helper()
	raw, err := server.store.PluginConfigValues(context.Background(), "toolbox")
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	return raw
}

func auditActions(t *testing.T, server *Server) map[string]int {
	t.Helper()
	events, err := server.store.ListAudit(context.Background(), 50)
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	actions := make(map[string]int, len(events))
	for _, event := range events {
		actions[event.Action]++
	}
	return actions
}

// The production failure: the plugin rejects the pushed document. The error is
// reported as a save failure, the previously stored document is back, and the
// audit does not claim the refused document was saved.
func TestSettingsSavePushFailureRollsBack(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{"baseUrl":"https://old.example","cooldownSec":10}`)
	rejectSettingsPush(server, errors.New("baseUrl is required when digestEnabled is true"))

	recorder := postSettingsForm(t, server, url.Values{
		"field.baseUrl":     {"https://new.example"},
		"field.cooldownSec": {"30"},
	})

	problem := settingsPageError(t, recorder)
	for _, want := range []string{"保存失败", "插件拒绝该配置", "已恢复原配置"} {
		if !strings.Contains(problem, want) {
			t.Fatalf("error = %q, want it to contain %q", problem, want)
		}
	}
	document := savedSettings(t, server)
	assertSetting(t, document, "baseUrl", `"https://old.example"`)
	assertSetting(t, document, "cooldownSec", `10`)
	if len(document) != 2 {
		t.Fatalf("rolled-back document has %d keys: %v", len(document), document)
	}
	if actions := auditActions(t, server); actions["plugin.settings.save"] != 0 {
		t.Fatalf("a refused save was recorded as saved: %v", actions)
	}
}

// A first save has no previous document to restore. Deleting the row the
// request created is the exact rollback, not keeping the refused values.
func TestSettingsSavePushFailureWithNoPreviousRowDeletesIt(t *testing.T) {
	server := settingsMergeServer(t)
	rejectSettingsPush(server, errors.New("settings rejected"))

	recorder := postSettingsForm(t, server, url.Values{
		"settings": {`{"baseUrl":"https://new.example"}`},
	})
	if problem := settingsPageError(t, recorder); !strings.Contains(problem, "保存失败") {
		t.Fatalf("error = %q, want a save failure", problem)
	}
	if raw := storedSettingsRaw(t, server); len(raw) != 0 {
		t.Fatalf("refused first save left a row behind: %s", raw)
	}
}

// A successful push keeps the existing behaviour: the new document replaces
// the old one and the save is audited as saved.
func TestSettingsSavePushSuccessReplacesOldValues(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{"baseUrl":"https://old.example","cooldownSec":10}`)
	pushes := 0
	server.SetSettingsPusher(func(context.Context, string) error {
		pushes++
		return nil
	})

	recorder := postSettingsForm(t, server, url.Values{
		"field.baseUrl": {"https://new.example"},
	})
	mustSettingsOK(t, recorder)
	if pushes != 1 {
		t.Fatalf("pushes = %d, want 1", pushes)
	}
	document := savedSettings(t, server)
	assertSetting(t, document, "baseUrl", `"https://new.example"`)
	assertSetting(t, document, "cooldownSec", `10`)
	if actions := auditActions(t, server); actions["plugin.settings.save"] != 1 {
		t.Fatalf("successful save audit = %v, want one plugin.settings.save", actions)
	}
}

// Clearing a field and then failing to push it must leave the cleared value in
// place, because that is still what the plugin enforces.
func TestSettingsClearPushFailureRollsBack(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{"baseUrl":"https://old.example","cooldownSec":10}`)
	rejectSettingsPush(server, errors.New("settings rejected"))

	recorder := postClearSetting(t, server, "baseUrl")

	if problem := settingsPageError(t, recorder); !strings.Contains(problem, "保存失败") {
		t.Fatalf("error = %q, want a save failure", problem)
	}
	document := savedSettings(t, server)
	assertSetting(t, document, "baseUrl", `"https://old.example"`)
	assertSetting(t, document, "cooldownSec", `10`)
	if actions := auditActions(t, server); actions["plugin.settings.clear"] != 0 {
		t.Fatalf("a refused clear was recorded as cleared: %v", actions)
	}
}

// An offline plugin is a different outcome for the operator: it gets its own
// wording, but the rollback is the same.
func TestSettingsSavePushUnavailableRollsBack(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{"baseUrl":"https://old.example"}`)
	rejectSettingsPush(server, fmt.Errorf("plugin is offline: %w", channel.ErrUnavailable))

	recorder := postSettingsForm(t, server, url.Values{
		"field.baseUrl": {"https://new.example"},
	})
	problem := settingsPageError(t, recorder)
	for _, want := range []string{"插件不在线", "已恢复原配置"} {
		if !strings.Contains(problem, want) {
			t.Fatalf("error = %q, want it to contain %q", problem, want)
		}
	}
	assertSetting(t, savedSettings(t, server), "baseUrl", `"https://old.example"`)
}

// errors.Is must see the sentinel through a wrapped runtime error; a plain
// message would report the plugin as rejecting a valid configuration.
func TestSettingsSavePushWrappedUnavailableIsDetected(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{"baseUrl":"https://old.example"}`)
	rejectSettingsPush(server, wrappedUnavailable{})

	recorder := postSettingsForm(t, server, url.Values{
		"field.baseUrl": {"https://new.example"},
	})
	if problem := settingsPageError(t, recorder); !strings.Contains(problem, "插件不在线") {
		t.Fatalf("error = %q, want the offline wording", problem)
	}
}

type wrappedUnavailable struct{}

func (wrappedUnavailable) Error() string {
	return "settings push: " + channel.ErrUnavailable.Error()
}

func (wrappedUnavailable) Is(target error) bool {
	return target == channel.ErrUnavailable
}
