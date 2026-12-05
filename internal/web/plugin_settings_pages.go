package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"relaybot/internal/hostlimits"
	"relaybot/internal/jsonschema"
	"relaybot/internal/store"
)

// settingsMaxBytes caps one plugin's stored settings document. Nested forms
// make it easy to submit an enormous array; the limit is enforced before the
// value reaches SQLite.
const settingsMaxBytes = hostlimits.SettingsMaxBytes

// settingsMaxDepth and settingsMaxArrayItems are structural limits that apply
// even when the plugin's schema does not declare maxItems or nesting bounds.
const (
	settingsMaxDepth      = hostlimits.SettingsMaxDepth
	settingsMaxArrayItems = hostlimits.SettingsMaxArrayItems
)

// SettingsPusher delivers the stored settings document to one online plugin
// session. The runtime implements it; the panel only needs this narrow contract.
type SettingsPusher func(ctx context.Context, pluginID string) error

// handlePluginSettingsSave validates the submitted form against the plugin's
// settings schema, stores the result and pushes it to the live session. A value
// that does not match its declared type is rejected with an error instead of
// being dropped silently.
func (s *Server) handlePluginSettingsSave(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	schema := s.pluginSettingsSchema(pluginID)
	if schema == nil {
		s.redirect(w, r, "", "该插件没有声明设置项")
		return
	}
	fields := parseSettingsSchema(schema)
	if len(fields) == 0 {
		s.redirect(w, r, "", "该插件的设置 schema 无法解析")
		return
	}
	stored := map[string]json.RawMessage{}
	if raw, err := s.store.PluginConfigValues(r.Context(), pluginID); err != nil {
		s.logger.Warn("load plugin settings", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "读取已保存的设置失败")
		return
	} else if len(raw) > 0 {
		_ = json.Unmarshal(raw, &stored)
	}

	if err := r.ParseForm(); err != nil {
		s.redirect(w, r, "", "表单解析失败")
		return
	}
	// Nested objects and arrays are submitted as one JSON document. The flat
	// field path below stays for simple forms and for older templates.
	if body := strings.TrimSpace(r.PostFormValue("settings")); body != "" {
		if err := s.savePluginSettingsJSON(r.Context(), pluginID, schema, stored, []byte(body)); err != nil {
			s.redirect(w, r, "", err.Error())
			return
		}
		_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.save", pluginID,
			"settings_json")
		s.pushPluginSettings(w, r, pluginID, "已保存设置并下发")
		return
	}
	// A secret's clear button posts "clear.<name>"; the value inputs are named
	// "field.<name>".
	cleared := make(map[string]bool, len(fields))
	for _, name := range r.PostForm["clear"] {
		cleared[name] = true
	}

	next := make(map[string]json.RawMessage, len(stored))
	for name, value := range stored {
		next[name] = value
	}
	for _, name := range settingsFieldNames(fields) {
		field := fields[name]
		kind := fieldKind(field)
		if kind == fieldUnsupported {
			continue
		}
		if cleared[name] {
			delete(next, name)
			continue
		}
		raw, present := r.PostForm["field."+name]
		text := ""
		if present && len(raw) > 0 {
			text = raw[0]
		}
		if isSecretField(field) && strings.TrimSpace(text) == "" {
			// An empty secret input means "keep what is stored".
			continue
		}
		if !present && kind != fieldBoolean {
			// A control that is not in the form was not rendered; the stored
			// value stays as it is.
			continue
		}
		value, err := coerceField(kind, field, text)
		if err != nil {
			s.redirect(w, r, "", fmt.Sprintf("设置项 %s：%s", labelFor(name, field), err.Error()))
			return
		}
		if value == nil {
			delete(next, name)
			continue
		}
		next[name] = value
	}

	document, err := json.Marshal(next)
	if err != nil {
		s.redirect(w, r, "", "序列化设置失败")
		return
	}
	if err := s.store.SavePluginConfig(r.Context(), pluginID, document); err != nil {
		s.logger.Warn("save plugin settings", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "保存设置失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.save", pluginID,
		settingsAuditDetail(next))
	s.pushPluginSettings(w, r, pluginID, "已保存设置并下发")
}

// handlePluginSettingsClear removes one stored field, including a secret.
func (s *Server) handlePluginSettingsClear(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	name := strings.TrimSpace(r.FormValue("field"))
	schema := s.pluginSettingsSchema(pluginID)
	if schema == nil {
		s.redirect(w, r, "", "该插件没有声明设置项")
		return
	}
	if _, declared := parseSettingsSchema(schema)[name]; name == "" || !declared {
		s.redirect(w, r, "", "该插件没有这个设置项")
		return
	}
	stored := map[string]json.RawMessage{}
	if raw, err := s.store.PluginConfigValues(r.Context(), pluginID); err != nil {
		s.redirect(w, r, "", "读取已保存的设置失败")
		return
	} else if len(raw) > 0 {
		_ = json.Unmarshal(raw, &stored)
	}
	delete(stored, name)
	document, err := json.Marshal(stored)
	if err != nil {
		s.redirect(w, r, "", "序列化设置失败")
		return
	}
	if err := s.store.SavePluginConfig(r.Context(), pluginID, document); err != nil {
		s.logger.Warn("clear plugin setting", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "清除设置失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.clear", pluginID, name)
	s.pushPluginSettings(w, r, pluginID, "已清除 "+name)
}

// pushPluginSettings hands the stored document to the live session. A failure
// is reported but the stored settings stay: the plugin gets them again when it
// re-registers.
func (s *Server) pushPluginSettings(w http.ResponseWriter, r *http.Request, pluginID, message string) {
	if s.settingsPusher == nil {
		s.redirect(w, r, message, "")
		return
	}
	if err := s.settingsPusher(r.Context(), pluginID); err != nil {
		s.logger.Warn("push plugin settings", "plugin", pluginID, "error", err)
		s.redirect(w, r, "设置已保存，但下发给插件失败："+s.publicError(err), "")
		return
	}
	s.redirect(w, r, message, "")
}

// pluginSettingsSchema returns the schema the plugin registered with. It is nil
// for an offline plugin or one without settings.
func (s *Server) pluginSettingsSchema(pluginID string) json.RawMessage {
	for _, plugin := range s.pluginViews() {
		if plugin.ID == pluginID {
			return plugin.SettingsSchema
		}
	}
	return nil
}

// savePluginSettingsJSON stores a nested settings document. Secrets are
// write-only: an absent or empty top-level secret keeps the stored value, and
// an explicit null clears it. The merged document is then validated against the
// plugin's schema and the structural limits.
func (s *Server) savePluginSettingsJSON(ctx context.Context, pluginID string, schema json.RawMessage,
	stored map[string]json.RawMessage, body []byte) error {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(body, &document); err != nil {
		return fmt.Errorf("设置必须是 JSON 对象：%v", err)
	}
	fields := parseSettingsSchema(schema)
	for name, field := range fields {
		if !isSecretField(field) {
			continue
		}
		value, present := document[name]
		switch {
		case !present:
			// A secret the request did not mention keeps the stored value: the
			// panel never shows the current value, so an untouched field must
			// not erase it.
			if previous, ok := stored[name]; ok {
				document[name] = previous
			}
		case isJSONNull(value):
			// An explicit null clears the secret, including from the document
			// pushed to the plugin. This must run before the empty-string case:
			// unmarshalling "null" into a string yields "" without an error,
			// so the empty-string check would otherwise keep the old value.
			delete(document, name)
		case isEmptyJSONString(value):
			if previous, ok := stored[name]; ok {
				document[name] = previous
			} else {
				delete(document, name)
			}
		}
	}
	merged, err := json.Marshal(document)
	if err != nil {
		return errors.New("序列化设置失败")
	}
	if len(merged) > settingsMaxBytes {
		return fmt.Errorf("设置总大小超过 %d KiB", settingsMaxBytes>>10)
	}
	if err := checkSettingsLimits(merged); err != nil {
		return err
	}
	if err := jsonschema.Validate(schema, merged); err != nil {
		return fmt.Errorf("设置校验失败：%v", err)
	}
	if err := s.store.SavePluginConfig(ctx, pluginID, merged); err != nil {
		s.logger.Warn("save plugin settings json", "plugin", pluginID, "error", err)
		return errors.New("保存设置失败")
	}
	return nil
}

func isEmptyJSONString(value json.RawMessage) bool {
	var text string
	return json.Unmarshal(value, &text) == nil && text == ""
}

func isJSONNull(value json.RawMessage) bool {
	return strings.TrimSpace(string(value)) == "null"
}

// checkSettingsLimits walks the document rather than trusting the schema to
// declare maxItems or a nesting bound.
func checkSettingsLimits(document []byte) error {
	var value any
	if err := json.Unmarshal(document, &value); err != nil {
		return fmt.Errorf("设置不是合法 JSON：%v", err)
	}
	return walkSettingsLimits(value, 1)
}

func walkSettingsLimits(value any, depth int) error {
	if depth > settingsMaxDepth {
		return fmt.Errorf("设置嵌套超过 %d 层", settingsMaxDepth)
	}
	switch typed := value.(type) {
	case map[string]any:
		for _, child := range typed {
			if err := walkSettingsLimits(child, depth+1); err != nil {
				return err
			}
		}
	case []any:
		if len(typed) > settingsMaxArrayItems {
			return fmt.Errorf("数组最多 %d 项", settingsMaxArrayItems)
		}
		for _, child := range typed {
			if err := walkSettingsLimits(child, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// coerceField validates one submitted value against its schema type and enum.
// A nil result with a nil error means "no value": the field is removed.
func coerceField(kind string, field schemaField, text string) (json.RawMessage, error) {
	switch kind {
	case fieldBoolean:
		return json.Marshal(text == "on" || text == "true" || text == "1")
	case fieldNumber:
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		value, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			return nil, errors.New("需要填写数字")
		}
		return json.Marshal(value)
	case fieldInteger:
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		value, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return nil, errors.New("需要填写整数")
		}
		return json.Marshal(value)
	case fieldEnum:
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		for _, option := range enumOptions(field.Enum) {
			if option == text {
				return json.Marshal(text)
			}
		}
		return nil, errors.New("不在可选值之内")
	default:
		if field.MaxLength != nil && *field.MaxLength > 0 && len([]rune(text)) > *field.MaxLength {
			return nil, fmt.Errorf("最多 %d 个字符", *field.MaxLength)
		}
		if strings.TrimSpace(text) == "" {
			return nil, nil
		}
		return json.Marshal(text)
	}
}

// settingsAuditDetail lists the stored field names, never the values: a secret
// must not reach the audit table either.
func settingsAuditDetail(values map[string]json.RawMessage) string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}
