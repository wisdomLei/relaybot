package jsonschema

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestValidateAcceptsMatchingObject(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"required": ["query"],
		"properties": {
			"query": {"type": "string", "minLength": 1},
			"limit": {"type": "integer", "minimum": 1, "maximum": 50},
			"tags": {"type": "array", "items": {"type": "string"}, "maxItems": 3}
		},
		"additionalProperties": false
	}`)
	value := json.RawMessage(`{"query":"hello","limit":10,"tags":["a","b"]}`)
	if err := Validate(schema, value); err != nil {
		t.Fatalf("validate: %v", err)
	}
}

func TestValidateReportsPath(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"properties": {"limit": {"type": "integer", "maximum": 5}}
	}`)
	err := Validate(schema, json.RawMessage(`{"limit":10}`))
	var validation *ValidationError
	if !errors.As(err, &validation) {
		t.Fatalf("error = %v, want ValidationError", err)
	}
	if validation.Path != "limit" {
		t.Fatalf("path = %q", validation.Path)
	}
}

func TestValidateRejectsRequiredAndAdditional(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"required":["name"],
		"properties":{"name":{"type":"string"}},
		"additionalProperties":false
	}`)
	if err := Validate(schema, json.RawMessage(`{"name":"ok","extra":1}`)); err == nil {
		t.Fatal("additional property was accepted")
	}
	if err := Validate(schema, json.RawMessage(`{}`)); err == nil {
		t.Fatal("missing required property was accepted")
	}
}

func TestValidateCombinators(t *testing.T) {
	schema := json.RawMessage(`{"oneOf":[{"type":"string"},{"type":"integer"}]}`)
	if err := Validate(schema, json.RawMessage(`"x"`)); err != nil {
		t.Fatalf("string: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`1`)); err != nil {
		t.Fatalf("integer: %v", err)
	}
	if err := Validate(schema, json.RawMessage(`true`)); err == nil {
		t.Fatal("boolean matched oneOf")
	}
}

func TestValidateEmptySchemaAcceptsAnything(t *testing.T) {
	if err := Validate(nil, json.RawMessage(`{"anything":true}`)); err != nil {
		t.Fatalf("empty schema: %v", err)
	}
}

func TestValidateRejectsInvalidValueJSON(t *testing.T) {
	if err := Validate(json.RawMessage(`{"type":"object"}`), json.RawMessage(`{`)); err == nil {
		t.Fatal("invalid value JSON was accepted")
	}
}
