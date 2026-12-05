package web

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// HostServiceInfo is the panel-side description of one host service a plugin
// can apply for. The runtime owns the names; this table owns what an
// administrator reads before deciding.
type HostServiceInfo struct {
	Name        string
	Description string
	// Risk is one of riskLow, riskMedium, riskHigh.
	Risk string
}

const (
	riskLow    = "low"
	riskMedium = "medium"
	riskHigh   = "high"
)

// hostServiceInfos lists every service a plugin may request. A name that is not
// listed here still renders, with its raw name and a high risk label, so a
// future host service never silently disappears from the dialog.
var hostServiceInfos = []HostServiceInfo{
	{Name: "history.query", Description: "读历史消息", Risk: riskLow},
	{Name: "history.get", Description: "读单条消息", Risk: riskLow},
	{Name: "media.read", Description: "读媒体文件", Risk: riskLow},
	{Name: "media.put", Description: "写入媒体", Risk: riskMedium},
	{Name: "message.send", Description: "发送消息", Risk: riskHigh},
	{Name: "message.recall", Description: "撤回自己发出的消息", Risk: riskMedium},
	{Name: "tools.list", Description: "列出工具", Risk: riskLow},
	{Name: "tools.call", Description: "调用其他插件工具", Risk: riskMedium},
	{Name: "channels.list", Description: "列出渠道", Risk: riskLow},
	{Name: "capabilities.get", Description: "读渠道能力", Risk: riskLow},
}

var hostServiceByName = func() map[string]HostServiceInfo {
	index := make(map[string]HostServiceInfo, len(hostServiceInfos))
	for _, info := range hostServiceInfos {
		index[info.Name] = info
	}
	return index
}()

func describeHostService(name string) HostServiceInfo {
	if info, ok := hostServiceByName[name]; ok {
		return info
	}
	return HostServiceInfo{Name: name, Description: name, Risk: riskHigh}
}

func riskLabel(risk string) string {
	switch risk {
	case riskLow:
		return "低"
	case riskMedium:
		return "中"
	case riskHigh:
		return "高"
	default:
		return "高"
	}
}

func riskClass(risk string) string {
	switch risk {
	case riskLow:
		return "ok"
	case riskMedium:
		return "warn"
	default:
		return "err"
	}
}

// CapabilityView is one requested host service in a plugin card: the human
// description, the risk level and the current decision.
type CapabilityView struct {
	Name        string
	Description string
	Risk        string
	RiskLabel   string
	RiskClass   string
	Granted     bool
	Pending     bool
	StateLabel  string
	StateClass  string
	RequestedAt string
	DecidedAt   string
}

func newCapabilityView(name string, granted, pending bool, requestedAt, decidedAt string) CapabilityView {
	info := describeHostService(name)
	view := CapabilityView{
		Name:        name,
		Description: info.Description,
		Risk:        info.Risk,
		RiskLabel:   riskLabel(info.Risk),
		RiskClass:   riskClass(info.Risk),
		Granted:     granted,
		Pending:     pending,
		RequestedAt: requestedAt,
		DecidedAt:   decidedAt,
	}
	switch {
	case pending:
		view.StateLabel = "待决定"
		view.StateClass = "warn"
	case granted:
		view.StateLabel = "已允许"
		view.StateClass = "ok"
	default:
		view.StateLabel = "已拒绝"
		view.StateClass = "err"
	}
	return view
}

// CapabilityGroupView is one plugin's block inside the authorization dialog.
type CapabilityGroupView struct {
	PluginID     string
	DisplayName  string
	Capabilities []CapabilityView
}

// SettingsFieldView is one control of a plugin settings form. Only the basic
// JSON Schema types are rendered; anything else becomes an Unsupported note.
type SettingsFieldView struct {
	Name        string
	Label       string
	Description string
	// Kind is text, number, integer, boolean, enum or unsupported.
	Kind string
	// Secret fields are write-only: the stored value is never rendered.
	Secret bool
	// HasValue is true when a value is stored, including a stored secret.
	HasValue  bool
	Value     string
	Checked   bool
	Options   []string
	Number    bool
	Integer   bool
	Min       string
	Max       string
	Step      string
	Required  bool
	MaxLength int
}

// SettingsComplexView is an array or object settings value. The panel renders
// it from SchemaJSON and submits the whole document as one `settings` field;
// the flat field path stays for simple controls.
type SettingsComplexView struct {
	Name        string
	Label       string
	Description string
	// Kind is array or object.
	Kind string
	// Secret is always false for complex values in this version: nested secrets
	// are not supported.
	Secret bool
	// JSON is the stored value (or the schema default) as compact JSON.
	JSON string
	// SchemaJSON is the property's own schema, including items/properties.
	SchemaJSON string
	// Unsupported marks a complex field the panel cannot edit safely, such as
	// one that declares secret on a nested value.
	Unsupported bool
}

const (
	fieldText        = "text"
	fieldNumber      = "number"
	fieldInteger     = "integer"
	fieldBoolean     = "boolean"
	fieldEnum        = "enum"
	fieldArray       = "array"
	fieldObject      = "object"
	fieldUnsupported = "unsupported"
)

// schemaField is the subset of JSON Schema the panel understands.
type schemaField struct {
	Type        string          `json:"type"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Enum        []any           `json:"enum"`
	Default     json.RawMessage `json:"default"`
	Secret      bool            `json:"secret"`
	Format      string          `json:"format"`
	Minimum     *float64        `json:"minimum"`
	Maximum     *float64        `json:"maximum"`
	MinLength   *int            `json:"minLength"`
	MaxLength   *int            `json:"maxLength"`
	Items       json.RawMessage `json:"items"`
	Properties  json.RawMessage `json:"properties"`
	// Raw is the original property schema, so nested arrays/objects can be
	// rendered from the same keywords the plugin declared.
	Raw json.RawMessage `json:"-"`
}

// parseSettingsSchema reads the property map of a plugin settings schema. A
// schema that is not an object with a properties map yields no fields.
func parseSettingsSchema(raw json.RawMessage) map[string]schemaField {
	if len(raw) == 0 {
		return nil
	}
	var document struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil
	}
	fields := make(map[string]schemaField, len(document.Properties))
	for name, property := range document.Properties {
		var field schemaField
		if err := json.Unmarshal(property, &field); err != nil {
			// Leave an unmarshalable property as an unsupported field rather
			// than dropping it from the form silently.
			fields[name] = schemaField{Type: "unsupported"}
			continue
		}
		field.Raw = property
		fields[name] = field
	}
	return fields
}

// settingsFieldNames returns the property names in stable order.
func settingsFieldNames(fields map[string]schemaField) []string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// isSecretField reports whether a value must be treated as write-only.
func isSecretField(field schemaField) bool {
	return field.Secret || field.Format == "password"
}

// fieldKind classifies one schema property. Arrays and nested objects are
// rendered as JSON editors; unknown types stay unsupported.
func fieldKind(field schemaField) string {
	if len(field.Enum) > 0 {
		return fieldEnum
	}
	switch field.Type {
	case "string":
		return fieldText
	case "number":
		return fieldNumber
	case "integer":
		return fieldInteger
	case "boolean":
		return fieldBoolean
	case "array":
		return fieldArray
	case "object":
		return fieldObject
	case "":
		// An untyped property with no enum is still a text input; JSON Schema
		// allows it and the plugin gets whatever string the operator typed.
		return fieldText
	default:
		return fieldUnsupported
	}
}

// formatFieldValue renders a stored JSON value for an input control.
func formatFieldValue(value json.RawMessage) string {
	if len(value) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(value, &text); err == nil {
		return text
	}
	var number float64
	if err := json.Unmarshal(value, &number); err == nil {
		return strings.TrimSuffix(fmt.Sprintf("%v", number), ".0")
	}
	var flag bool
	if err := json.Unmarshal(value, &flag); err == nil {
		if flag {
			return "true"
		}
		return "false"
	}
	return strings.TrimSpace(string(value))
}
