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

	"github.com/wisdomLei/relaybot/internal/hostlimits"
	"github.com/wisdomLei/relaybot/internal/jsonschema"
	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/sdk/channel"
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
	// previous is the document exactly as stored before this request. A refused
	// push rolls the row back to it; with no row before, the rollback removes
	// the row this request created.
	previous, err := s.store.PluginConfigValues(r.Context(), pluginID)
	if err != nil {
		s.logger.Warn("load plugin settings", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "读取已保存的设置失败")
		return
	}
	stored := map[string]json.RawMessage{}
	if len(previous) > 0 {
		_ = json.Unmarshal(previous, &stored)
	}

	if err := r.ParseForm(); err != nil {
		s.redirect(w, r, "", "表单解析失败")
		return
	}
	// One save path: the stored document is the base, the optional `settings`
	// JSON document is merged over it, then the flat `field.*` controls are
	// applied on top. A request that omits a value keeps what is stored; it
	// never replaces the whole document with a partial one.
	body := strings.TrimSpace(r.PostFormValue("settings"))
	jsonPosted := body != ""
	next := copySettings(stored)
	if jsonPosted {
		var document map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &document); err != nil {
			s.redirect(w, r, "", fmt.Sprintf("设置必须是 JSON 对象：%v", err))
			return
		}
		mergeSettingsDocument(next, document, stored, fields)
	}
	if errMsg := applyFlatSettings(r, fields, next, jsonPosted); errMsg != "" {
		s.redirect(w, r, "", errMsg)
		return
	}

	document, err := json.Marshal(next)
	if err != nil {
		s.redirect(w, r, "", "序列化设置失败")
		return
	}
	// Only the JSON form is validated. The flat-only path predates schema
	// validation and stays lenient, as it always was.
	if jsonPosted {
		if err := validateSettingsDocument(schema, document); err != nil {
			s.redirect(w, r, "", err.Error())
			return
		}
	}
	if err := s.store.SavePluginConfig(r.Context(), pluginID, document); err != nil {
		s.logger.Warn("save plugin settings", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "保存设置失败")
		return
	}
	auditDetail := settingsAuditDetail(next)
	if jsonPosted {
		auditDetail = "settings_json"
	}
	// The plugin gets the new document before it is recorded as saved: a plugin
	// that refuses it leaves the host on the old document, so the audit must
	// not claim the new one is live.
	if err := s.deliverPluginSettings(r.Context(), pluginID); err != nil {
		s.logger.Warn("push plugin settings", "plugin", pluginID, "error", err)
		problem := s.rollbackPluginSettings(r.Context(), pluginID, previous, err)
		_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.save.failed", pluginID, auditDetail)
		s.redirect(w, r, "", problem)
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.save", pluginID, auditDetail)
	s.redirect(w, r, "已保存设置并下发", "")
}

// copySettings returns a shallow copy of a settings document. The caller edits
// the copy so a failed save leaves the stored map untouched.
func copySettings(stored map[string]json.RawMessage) map[string]json.RawMessage {
	next := make(map[string]json.RawMessage, len(stored))
	for name, value := range stored {
		next[name] = value
	}
	return next
}

// mergeSettingsDocument merges one submitted JSON document into next, which
// already holds the stored values. Keys the document does not mention keep
// their stored value. For declared secret fields an empty string also keeps the
// stored value (the panel never renders the current secret), while an explicit
// null removes the key; every other value is written as given.
func mergeSettingsDocument(next, document, stored map[string]json.RawMessage, fields map[string]schemaField) {
	for name, value := range document {
		if field, declared := fields[name]; declared && isSecretField(field) {
			switch {
			case isJSONNull(value):
				// An explicit null clears the secret. This must run before the
				// empty-string case: "null" unmarshals into a string as "" without
				// an error.
				delete(next, name)
			case isEmptyJSONString(value):
				if previous, ok := stored[name]; ok {
					next[name] = previous
				}
			default:
				next[name] = value
			}
			continue
		}
		if isJSONNull(value) {
			delete(next, name)
			continue
		}
		next[name] = value
	}
}

// applyFlatSettings applies the `clear` and `field.*` controls to next. An
// empty error string means the values were applied. A secret with an empty
// input keeps what is stored; a control missing from the form is skipped, with
// one exception: in a flat-only form an unchecked checkbox is simply absent, so
// an absent boolean means false there. When a JSON document was posted too, the
// browser disables the flat controls after copying them into it, so an absent
// boolean must not overwrite the document's value.
func applyFlatSettings(r *http.Request, fields map[string]schemaField, next map[string]json.RawMessage, jsonPosted bool) string {
	// A secret's clear button posts "clear.<name>"; the value inputs are named
	// "field.<name>".
	cleared := make(map[string]bool, len(fields))
	for _, name := range r.PostForm["clear"] {
		cleared[name] = true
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
		if !present && (kind != fieldBoolean || jsonPosted) {
			// A control that is not in the form was not rendered; the stored
			// value stays as it is.
			continue
		}
		value, err := coerceField(kind, field, text)
		if err != nil {
			return fmt.Sprintf("设置项 %s：%s", labelFor(name, field), err.Error())
		}
		if value == nil {
			delete(next, name)
			continue
		}
		next[name] = value
	}
	return ""
}

// validateSettingsDocument enforces the size, structural and schema limits on
// a merged settings document.
func validateSettingsDocument(schema json.RawMessage, merged []byte) error {
	if len(merged) > settingsMaxBytes {
		return fmt.Errorf("设置总大小超过 %d KiB", settingsMaxBytes>>10)
	}
	if err := checkSettingsLimits(merged); err != nil {
		return err
	}
	if err := jsonschema.Validate(schema, merged); err != nil {
		return fmt.Errorf("设置校验失败：%v", err)
	}
	return nil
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
	previous, err := s.store.PluginConfigValues(r.Context(), pluginID)
	if err != nil {
		s.redirect(w, r, "", "读取已保存的设置失败")
		return
	}
	stored := map[string]json.RawMessage{}
	if len(previous) > 0 {
		_ = json.Unmarshal(previous, &stored)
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
	// A cleared field the plugin never accepted must not stay cleared: the
	// plugin keeps enforcing the old document, so the host restores it too.
	if err := s.deliverPluginSettings(r.Context(), pluginID); err != nil {
		s.logger.Warn("push plugin settings", "plugin", pluginID, "error", err)
		problem := s.rollbackPluginSettings(r.Context(), pluginID, previous, err)
		_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.clear.failed", pluginID, name)
		s.redirect(w, r, "", problem)
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings.clear", pluginID, name)
	s.redirect(w, r, "已清除 "+name, "")
}

// deliverPluginSettings hands the stored document to the live session. A nil
// pusher is a no-op: the plugin receives the values when it registers, exactly
// as before a runtime existed.
func (s *Server) deliverPluginSettings(ctx context.Context, pluginID string) error {
	if s.settingsPusher == nil {
		return nil
	}
	return s.settingsPusher(ctx, pluginID)
}

// rollbackPluginSettings puts the plugin_config row back to the document it
// held before the request and returns the operator-facing error. When the
// plugin had no row, deleting the one this request created is the exact
// rollback. A failed restore is logged and named in the error: the operator
// must know the host may still hold a value the plugin refused.
func (s *Server) rollbackPluginSettings(ctx context.Context, pluginID string, previous json.RawMessage, pushErr error) string {
	offline := errors.Is(pushErr, channel.ErrUnavailable)
	problem := "保存失败：插件拒绝该配置：" + s.publicError(pushErr)
	if offline {
		problem = "保存失败：插件不在线：" + s.publicError(pushErr)
	}
	restoreErr := s.restorePluginSettings(ctx, pluginID, previous)
	if restoreErr != nil {
		s.logger.Warn("restore plugin settings", "plugin", pluginID, "error", restoreErr)
		return problem + "（恢复原配置失败：" + s.publicError(restoreErr) + "，可能仍保留了新值）"
	}
	if offline {
		return "保存失败：插件不在线，已恢复原配置：" + s.publicError(pushErr)
	}
	return problem + "（已恢复原配置）"
}

// restorePluginSettings writes the previous document back, or deletes the row
// when the plugin had none.
func (s *Server) restorePluginSettings(ctx context.Context, pluginID string, previous json.RawMessage) error {
	if len(previous) == 0 {
		return s.store.DeletePluginConfig(ctx, pluginID)
	}
	return s.store.SavePluginConfig(ctx, pluginID, previous)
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

// savePluginSettingsJSON stores a nested settings document. The stored values
// are the base: keys the request does not mention keep their value, so this is
// the same merge the panel uses. Secrets are write-only: an absent or empty
// top-level secret keeps the stored value, and an explicit null clears it. The
// merged document is then validated against the plugin's schema and the
// structural limits.
func (s *Server) savePluginSettingsJSON(ctx context.Context, pluginID string, schema json.RawMessage,
	stored map[string]json.RawMessage, body []byte) error {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(body, &document); err != nil {
		return fmt.Errorf("设置必须是 JSON 对象：%v", err)
	}
	next := copySettings(stored)
	mergeSettingsDocument(next, document, stored, parseSettingsSchema(schema))
	merged, err := json.Marshal(next)
	if err != nil {
		return errors.New("序列化设置失败")
	}
	if err := validateSettingsDocument(schema, merged); err != nil {
		return err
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
