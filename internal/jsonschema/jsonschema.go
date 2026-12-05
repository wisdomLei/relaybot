// Package jsonschema validates JSON values against the subset of JSON Schema
// used by RelayBot plugin tools and settings. It is deliberately small: the
// host must not pull a full JSON Schema implementation for the handful of
// keywords the extension contract promises.
//
// Supported keywords:
//
//	type, enum, const, required, properties, additionalProperties, items,
//	minLength, maxLength, minimum, maximum, pattern, minItems, maxItems,
//	allOf, anyOf, oneOf, not
//
// Unknown keywords are ignored. In particular $ref and remote schemas are not
// resolved; a schema that uses them is treated as the keywords it spells out.
package jsonschema

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ValidationError describes the first value that did not match the schema.
type ValidationError struct {
	Path    string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Path == "" {
		return e.Message
	}
	return e.Path + ": " + e.Message
}

func invalid(path, format string, args ...any) error {
	return &ValidationError{Path: path, Message: fmt.Sprintf(format, args...)}
}

// Validate checks value against schema. Both arguments are JSON documents. A
// nil/empty schema accepts anything, matching JSON Schema's "true" schema.
func Validate(schema, value json.RawMessage) error {
	if len(strings.TrimSpace(string(schema))) == 0 {
		return nil
	}
	var document any
	if err := decode(schema, &document); err != nil {
		return fmt.Errorf("schema is not valid JSON: %w", err)
	}
	var instance any
	if err := decode(value, &instance); err != nil {
		return fmt.Errorf("value is not valid JSON: %w", err)
	}
	return validate(document, instance, "")
}

// ValidateValue is the same check for values that are already decoded.
func ValidateValue(schema json.RawMessage, value any) error {
	if len(strings.TrimSpace(string(schema))) == 0 {
		return nil
	}
	var document any
	if err := decode(schema, &document); err != nil {
		return fmt.Errorf("schema is not valid JSON: %w", err)
	}
	return validate(document, value, "")
}

func decode(data json.RawMessage, target *any) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.UseNumber()
	return decoder.Decode(target)
}

func validate(schema, value any, path string) error {
	switch typed := schema.(type) {
	case nil:
		return nil
	case bool:
		if !typed {
			return invalid(path, "value is not allowed")
		}
		return nil
	case map[string]any:
		return validateObjectSchema(typed, value, path)
	default:
		// A malformed schema is not a value error; ignore it rather than
		// rejecting every call.
		return nil
	}
}

func validateObjectSchema(schema map[string]any, value any, path string) error {
	if err := validateType(schema["type"], value, path); err != nil {
		return err
	}
	if enum, ok := schema["enum"].([]any); ok && len(enum) > 0 {
		if !containsJSON(enum, value) {
			return invalid(path, "value is not one of the allowed values")
		}
	}
	if constant, ok := schema["const"]; ok && !jsonEqual(constant, value) {
		return invalid(path, "value does not match the required constant")
	}
	if err := validateStringKeywords(schema, value, path); err != nil {
		return err
	}
	if err := validateNumberKeywords(schema, value, path); err != nil {
		return err
	}
	if err := validateObjectKeywords(schema, value, path); err != nil {
		return err
	}
	if err := validateArrayKeywords(schema, value, path); err != nil {
		return err
	}
	if err := validateCombinators(schema, value, path); err != nil {
		return err
	}
	return nil
}

func validateType(rawType any, value any, path string) error {
	switch typed := rawType.(type) {
	case nil:
		return nil
	case string:
		if !matchesType(typed, value) {
			return invalid(path, "expected %s", typed)
		}
		return nil
	case []any:
		for _, option := range typed {
			name, ok := option.(string)
			if ok && matchesType(name, value) {
				return nil
			}
		}
		return invalid(path, "value has the wrong type")
	default:
		return nil
	}
}

func matchesType(name string, value any) bool {
	switch name {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "null":
		return value == nil
	case "number":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		_, err := number.Float64()
		return err == nil
	case "integer":
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		parsed, err := number.Float64()
		return err == nil && !math.IsInf(parsed, 0) && parsed == math.Trunc(parsed)
	default:
		return true
	}
}

func validateStringKeywords(schema map[string]any, value any, path string) error {
	text, ok := value.(string)
	if !ok {
		return nil
	}
	if schema["minLength"] != nil {
		if minimum, ok := intValue(schema["minLength"]); ok && utf8.RuneCountInString(text) < minimum {
			return invalid(path, "string is shorter than %d characters", minimum)
		}
	}
	if schema["maxLength"] != nil {
		if maximum, ok := intValue(schema["maxLength"]); ok && utf8.RuneCountInString(text) > maximum {
			return invalid(path, "string is longer than %d characters", maximum)
		}
	}
	if rawPattern, ok := schema["pattern"].(string); ok && rawPattern != "" {
		pattern, err := regexp.Compile(rawPattern)
		if err == nil && !pattern.MatchString(text) {
			return invalid(path, "string does not match the required pattern")
		}
	}
	return nil
}

func validateNumberKeywords(schema map[string]any, value any, path string) error {
	number, ok := value.(json.Number)
	if !ok {
		return nil
	}
	parsed, err := number.Float64()
	if err != nil {
		return nil
	}
	if schema["minimum"] != nil {
		if minimum, ok := floatValue(schema["minimum"]); ok && parsed < minimum {
			return invalid(path, "number is below the minimum")
		}
	}
	if schema["maximum"] != nil {
		if maximum, ok := floatValue(schema["maximum"]); ok && parsed > maximum {
			return invalid(path, "number is above the maximum")
		}
	}
	return nil
}

func validateObjectKeywords(schema map[string]any, value any, path string) error {
	object, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	if required, ok := schema["required"].([]any); ok {
		for _, item := range required {
			name, ok := item.(string)
			if !ok || name == "" {
				continue
			}
			if _, exists := object[name]; !exists {
				return invalid(joinPath(path, name), "is required")
			}
		}
	}
	properties, _ := schema["properties"].(map[string]any)
	for name, propertySchema := range properties {
		if propertyValue, exists := object[name]; exists {
			if err := validate(propertySchema, propertyValue, joinPath(path, name)); err != nil {
				return err
			}
		}
	}
	additional, hasAdditional := schema["additionalProperties"]
	if hasAdditional {
		if allow, ok := additional.(bool); ok && !allow {
			for name := range object {
				if _, declared := properties[name]; !declared {
					return invalid(joinPath(path, name), "is not an allowed property")
				}
			}
		} else if additionalSchema, ok := additional.(map[string]any); ok {
			for name, propertyValue := range object {
				if _, declared := properties[name]; declared {
					continue
				}
				if err := validate(additionalSchema, propertyValue, joinPath(path, name)); err != nil {
					return err
				}
			}
		}
	}
	if schema["minProperties"] != nil {
		if minimum, ok := intValue(schema["minProperties"]); ok && len(object) < minimum {
			return invalid(path, "object has too few properties")
		}
	}
	if schema["maxProperties"] != nil {
		if maximum, ok := intValue(schema["maxProperties"]); ok && len(object) > maximum {
			return invalid(path, "object has too many properties")
		}
	}
	return nil
}

func validateArrayKeywords(schema map[string]any, value any, path string) error {
	array, ok := value.([]any)
	if !ok {
		return nil
	}
	if schema["minItems"] != nil {
		if minimum, ok := intValue(schema["minItems"]); ok && len(array) < minimum {
			return invalid(path, "array has too few items")
		}
	}
	if schema["maxItems"] != nil {
		if maximum, ok := intValue(schema["maxItems"]); ok && len(array) > maximum {
			return invalid(path, "array has too many items")
		}
	}
	if items, exists := schema["items"]; exists {
		for index, item := range array {
			if err := validate(items, item, fmt.Sprintf("%s[%d]", path, index)); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateCombinators(schema map[string]any, value any, path string) error {
	if allOf, ok := schema["allOf"].([]any); ok {
		for _, item := range allOf {
			if err := validate(item, value, path); err != nil {
				return err
			}
		}
	}
	if anyOf, ok := schema["anyOf"].([]any); ok && len(anyOf) > 0 {
		matched := false
		for _, item := range anyOf {
			if validate(item, value, path) == nil {
				matched = true
				break
			}
		}
		if !matched {
			return invalid(path, "value does not match any allowed schema")
		}
	}
	if oneOf, ok := schema["oneOf"].([]any); ok && len(oneOf) > 0 {
		matches := 0
		for _, item := range oneOf {
			if validate(item, value, path) == nil {
				matches++
			}
		}
		if matches != 1 {
			return invalid(path, "value must match exactly one allowed schema")
		}
	}
	if not, ok := schema["not"]; ok {
		if validate(not, value, path) == nil {
			return invalid(path, "value matches a forbidden schema")
		}
	}
	return nil
}

func containsJSON(values []any, target any) bool {
	for _, value := range values {
		if jsonEqual(value, target) {
			return true
		}
	}
	return false
}

func jsonEqual(left, right any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	if leftErr != nil || rightErr != nil {
		return reflect.DeepEqual(left, right)
	}
	return string(leftJSON) == string(rightJSON)
}

func intValue(value any) (int, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Int64()
		return int(parsed), err == nil
	case float64:
		return int(typed), typed == math.Trunc(typed)
	case int:
		return typed, true
	default:
		return 0, false
	}
}

func floatValue(value any) (float64, bool) {
	switch typed := value.(type) {
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	default:
		return 0, false
	}
}

func joinPath(base, name string) string {
	if base == "" {
		return name
	}
	return base + "." + name
}
