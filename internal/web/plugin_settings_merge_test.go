package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/internal/store"
)

// mergeSettingsSchema mixes the two submission shapes the settings page uses:
// arrays/objects travel in the hidden `settings` JSON document, scalars travel
// as `field.*` controls.
const mergeSettingsSchema = `{
	"type": "object",
	"properties": {
		"wakeNames":   { "type": "array", "items": { "type": "string" } },
		"baseUrl":     { "type": "string" },
		"cooldownSec": { "type": "integer" },
		"prefix":      { "type": "string" },
		"enabled":     { "type": "boolean" },
		"token":       { "type": "string", "secret": true }
	}
}`

// settingsMergeServer is a test server whose only plugin is "toolbox" with the
// mixed schema above.
func settingsMergeServer(t *testing.T) *Server {
	t.Helper()
	server := newTestServer(t)
	server.pluginSource = func() []PluginView {
		return []PluginView{{ID: "toolbox", SettingsSchema: json.RawMessage(mergeSettingsSchema)}}
	}
	return server
}

func seedSettings(t *testing.T, server *Server, document string) {
	t.Helper()
	if err := server.store.SavePluginConfig(context.Background(), "toolbox", json.RawMessage(document)); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
}

func postSettingsForm(t *testing.T, server *Server, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/plugins/toolbox/settings",
		strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetPathValue("pluginId", "toolbox")
	recorder := httptest.NewRecorder()
	server.handlePluginSettingsSave(recorder, request, store.AdminSession{Actor: "admin"})
	return recorder
}

func settingsPageError(t *testing.T, recorder *httptest.ResponseRecorder) string {
	t.Helper()
	location := recorder.Header().Get("Location")
	if location == "" {
		t.Fatalf("no redirect; status = %d", recorder.Code)
	}
	parsed, err := url.Parse(location)
	if err != nil {
		t.Fatalf("parse location %q: %v", location, err)
	}
	return parsed.Query().Get("err")
}

func mustSettingsOK(t *testing.T, recorder *httptest.ResponseRecorder) {
	t.Helper()
	if problem := settingsPageError(t, recorder); problem != "" {
		t.Fatalf("save reported an error: %s", problem)
	}
}

// assertSetting compares one stored value with the expected JSON text.
func assertSetting(t *testing.T, document map[string]json.RawMessage, name, want string) {
	t.Helper()
	raw, ok := document[name]
	if !ok {
		t.Fatalf("setting %q is missing from %v", name, document)
	}
	var gotValue, wantValue any
	if err := json.Unmarshal(raw, &gotValue); err != nil {
		t.Fatalf("decode %q (%s): %v", name, raw, err)
	}
	if err := json.Unmarshal([]byte(want), &wantValue); err != nil {
		t.Fatalf("decode want %q: %v", want, err)
	}
	if !reflect.DeepEqual(gotValue, wantValue) {
		t.Fatalf("setting %q = %s, want %s", name, raw, want)
	}
}

func assertNoSetting(t *testing.T, document map[string]json.RawMessage, name string) {
	t.Helper()
	if raw, ok := document[name]; ok {
		t.Fatalf("setting %q = %s, want it removed", name, raw)
	}
}

// The bug: a form with array/object fields posts only the hidden JSON document.
// Scalars it does not mention must keep their stored values.
func TestSettingsSaveJSONKeepsUnsubmittedScalars(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{
		"wakeNames": ["旧"],
		"baseUrl": "https://old.example",
		"cooldownSec": 10,
		"prefix": "p",
		"enabled": true
	}`)

	recorder := postSettingsForm(t, server, url.Values{
		"settings": {`{"wakeNames":["A"]}`},
	})
	mustSettingsOK(t, recorder)

	document := savedSettings(t, server)
	assertSetting(t, document, "wakeNames", `["A"]`)
	assertSetting(t, document, "baseUrl", `"https://old.example"`)
	assertSetting(t, document, "cooldownSec", `10`)
	assertSetting(t, document, "prefix", `"p"`)
	assertSetting(t, document, "enabled", `true`)
}

// Arrays come from the JSON document and scalars from field.* controls in the
// same request; both must land, and untouched stored values must survive.
func TestSettingsSaveMergesJSONAndFlatFields(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{
		"wakeNames": ["旧"],
		"baseUrl": "https://old.example",
		"cooldownSec": 10,
		"prefix": "keep-me",
		"enabled": true
	}`)

	recorder := postSettingsForm(t, server, url.Values{
		"settings":         {`{"wakeNames":["A"],"baseUrl":"https://json.example","enabled":false}`},
		"field.baseUrl":     {"https://x.example"},
		"field.cooldownSec": {"30"},
	})
	mustSettingsOK(t, recorder)

	document := savedSettings(t, server)
	assertSetting(t, document, "wakeNames", `["A"]`)
	// field.* is the control the operator actually sees, so it wins over the
	// JSON copy of the same field.
	assertSetting(t, document, "baseUrl", `"https://x.example"`)
	assertSetting(t, document, "cooldownSec", `30`)
	assertSetting(t, document, "prefix", `"keep-me"`)
	// The browser disables the flat controls once it copied them into the JSON
	// document, so an absent checkbox must not overwrite the document's value.
	assertSetting(t, document, "enabled", `false`)
}

// A form without array/object fields posts only field.* controls; an array the
// request does not mention must stay.
func TestSettingsSaveFlatOnlyKeepsStoredArrays(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{
		"wakeNames": ["旧"],
		"baseUrl": "https://old.example",
		"cooldownSec": 10
	}`)

	recorder := postSettingsForm(t, server, url.Values{
		"field.baseUrl": {"https://new.example"},
	})
	mustSettingsOK(t, recorder)

	document := savedSettings(t, server)
	assertSetting(t, document, "wakeNames", `["旧"]`)
	assertSetting(t, document, "baseUrl", `"https://new.example"`)
	assertSetting(t, document, "cooldownSec", `10`)
}

// An empty secret control keeps the stored secret; an explicit null clears it.
// Both submission shapes must agree with the existing JSON-path tests.
func TestSettingsSaveSecretSemanticsAcrossShapes(t *testing.T) {
	t.Run("json absent keeps", func(t *testing.T) {
		server := settingsMergeServer(t)
		seedSettings(t, server, `{"token":"old-secret","baseUrl":"https://old.example"}`)
		mustSettingsOK(t, postSettingsForm(t, server, url.Values{
			"settings": {`{"baseUrl":"https://new.example"}`},
		}))
		document := savedSettings(t, server)
		assertSetting(t, document, "token", `"old-secret"`)
		assertSetting(t, document, "baseUrl", `"https://new.example"`)
	})
	t.Run("json empty keeps", func(t *testing.T) {
		server := settingsMergeServer(t)
		seedSettings(t, server, `{"token":"old-secret"}`)
		mustSettingsOK(t, postSettingsForm(t, server, url.Values{
			"settings": {`{"token":""}`},
		}))
		assertSetting(t, savedSettings(t, server), "token", `"old-secret"`)
	})
	t.Run("json null clears", func(t *testing.T) {
		server := settingsMergeServer(t)
		seedSettings(t, server, `{"token":"old-secret","baseUrl":"https://old.example"}`)
		mustSettingsOK(t, postSettingsForm(t, server, url.Values{
			"settings": {`{"token":null}`},
		}))
		document := savedSettings(t, server)
		assertNoSetting(t, document, "token")
		assertSetting(t, document, "baseUrl", `"https://old.example"`)
	})
	t.Run("flat empty keeps", func(t *testing.T) {
		server := settingsMergeServer(t)
		seedSettings(t, server, `{"token":"old-secret","baseUrl":"https://old.example"}`)
		mustSettingsOK(t, postSettingsForm(t, server, url.Values{
			"field.baseUrl": {"https://new.example"},
			"field.token":   {""},
		}))
		assertSetting(t, savedSettings(t, server), "token", `"old-secret"`)
	})
}

// The browser script submits null for an emptied non-secret control; the host
// must interpret that as "remove the stored value".
func TestSettingsSaveExplicitNullRemovesNonSecret(t *testing.T) {
	server := settingsMergeServer(t)
	seedSettings(t, server, `{"baseUrl":"https://old.example","cooldownSec":10}`)

	recorder := postSettingsForm(t, server, url.Values{
		"settings": {`{"baseUrl":null}`},
	})
	mustSettingsOK(t, recorder)

	document := savedSettings(t, server)
	assertNoSetting(t, document, "baseUrl")
	assertSetting(t, document, "cooldownSec", `10`)
}

// Merging must not relax validation: a wrong type is still rejected and nothing
// is written.
func TestSettingsSaveRejectsInvalidMergedDocument(t *testing.T) {
	server := settingsMergeServer(t)
	const seeded = `{"wakeNames":["旧"],"baseUrl":"https://old.example"}`
	seedSettings(t, server, seeded)

	recorder := postSettingsForm(t, server, url.Values{
		"settings": {`{"wakeNames":"not-array"}`},
	})

	problem := settingsPageError(t, recorder)
	if !strings.Contains(problem, "设置校验失败") {
		t.Fatalf("error = %q, want a schema validation error", problem)
	}
	document := savedSettings(t, server)
	assertSetting(t, document, "wakeNames", `["旧"]`)
	assertSetting(t, document, "baseUrl", `"https://old.example"`)
}
