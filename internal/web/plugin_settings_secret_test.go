package web

import (
	"context"
	"encoding/json"
	"testing"
)

const secretSettingsSchema = `{
	"type": "object",
	"properties": {
		"token": { "type": "string", "secret": true },
		"name":  { "type": "string" }
	}
}`

func storedSecretSettings() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"token": json.RawMessage(`"old-secret"`),
		"name":  json.RawMessage(`"old"`),
	}
}

func savedSettings(t *testing.T, server *Server) map[string]json.RawMessage {
	t.Helper()
	raw, err := server.store.PluginConfigValues(context.Background(), "toolbox")
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("decode settings: %v\n%s", err, raw)
	}
	return document
}

// An explicit null clears a secret from both the stored document and the one
// pushed to the plugin. Regression: "null" unmarshals into a string as ""
// without an error, so an empty-string check that runs first kept the value.
func TestSavePluginSettingsJSONClearsSecretOnExplicitNull(t *testing.T) {
	server := newTestServer(t)
	err := server.savePluginSettingsJSON(context.Background(), "toolbox",
		json.RawMessage(secretSettingsSchema), storedSecretSettings(),
		[]byte(`{"token":null,"name":"renamed"}`))
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	document := savedSettings(t, server)
	if _, ok := document["token"]; ok {
		t.Fatalf("explicit null kept the secret: %s", document["token"])
	}
	if string(document["name"]) != `"renamed"` {
		t.Fatalf("name = %s, want renamed", document["name"])
	}
}

// An empty or absent secret keeps the stored value: the panel never renders the
// current value, so leaving the field untouched must not erase it.
func TestSavePluginSettingsJSONKeepsSecretOnEmptyOrAbsent(t *testing.T) {
	for name, body := range map[string]string{
		"empty":  `{"token":"","name":"renamed"}`,
		"absent": `{"name":"renamed"}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := newTestServer(t)
			err := server.savePluginSettingsJSON(context.Background(), "toolbox",
				json.RawMessage(secretSettingsSchema), storedSecretSettings(),
				[]byte(body))
			if err != nil {
				t.Fatalf("save: %v", err)
			}
			document := savedSettings(t, server)
			if string(document["token"]) != `"old-secret"` {
				t.Fatalf("token = %s, want the stored secret", document["token"])
			}
		})
	}
}
