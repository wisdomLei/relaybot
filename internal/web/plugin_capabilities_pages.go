package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

// loadPluginCapabilities fills the "宿主服务" block of every plugin card from
// the capability rows. A plugin that requested nothing gets an empty list.
func (s *Server) loadPluginCapabilities(ctx context.Context, plugins []PluginView) {
	for index := range plugins {
		rows, err := s.store.ListPluginCapabilities(ctx, plugins[index].ID)
		if err != nil {
			s.logger.Warn("load plugin capabilities", "plugin", plugins[index].ID, "error", err)
			continue
		}
		views := make([]CapabilityView, 0, len(rows))
		for _, row := range rows {
			pending := !row.Decided()
			views = append(views, newCapabilityView(row.Capability, row.Granted, pending,
				row.RequestedAt.Format("2006-01-02 15:04:05"), row.DecidedAt.Format("2006-01-02 15:04:05")))
		}
		plugins[index].Capabilities = views
		plugins[index].PendingPermissions = 0
		for _, view := range views {
			if view.Pending {
				plugins[index].PendingPermissions++
			}
		}
	}
}

// pendingCapabilityGroups builds the authorization dialog content: one group
// per plugin that still has an undecided request. Online plugins keep their
// display name; a plugin that went offline is shown by id so its rows are not
// stranded.
func (s *Server) pendingCapabilityGroups(ctx context.Context, plugins []PluginView) []CapabilityGroupView {
	names := make(map[string]string, len(plugins))
	for _, plugin := range plugins {
		names[plugin.ID] = plugin.DisplayName
	}
	rows, err := s.store.ListPendingCapabilities(ctx)
	if err != nil {
		s.logger.Warn("load pending capabilities", "error", err)
		return nil
	}
	groups := make([]CapabilityGroupView, 0, 2)
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		position, ok := index[row.PluginID]
		if !ok {
			name := names[row.PluginID]
			if name == "" {
				name = row.PluginID
			}
			groups = append(groups, CapabilityGroupView{PluginID: row.PluginID, DisplayName: name})
			position = len(groups) - 1
			index[row.PluginID] = position
		}
		groups[position].Capabilities = append(groups[position].Capabilities,
			newCapabilityView(row.Capability, false, true, "", ""))
	}
	return groups
}

// handlePluginCapabilitiesApprove records the decisions from the authorization
// dialog. The form posts one "allow" value per capability the administrator
// kept switched on; everything else the plugin asked for is denied.
func (s *Server) handlePluginCapabilitiesApprove(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pending, err := s.store.ListPendingCapabilities(r.Context())
	if err != nil {
		s.logger.Warn("list pending capabilities", "error", err)
		s.redirect(w, r, "", "读取待授权项失败")
		return
	}
	if len(pending) == 0 {
		s.redirect(w, r, "没有待授权的宿主服务", "")
		return
	}
	if err := r.ParseForm(); err != nil {
		s.redirect(w, r, "", "表单解析失败")
		return
	}
	allowed := make(map[string]bool, len(pending))
	for _, value := range r.PostForm["allow"] {
		pluginID, capability, ok := strings.Cut(value, ":")
		if !ok {
			continue
		}
		allowed[pluginID+":"+capability] = true
	}

	byPlugin := make(map[string][]string, len(pending))
	order := make([]string, 0, len(pending))
	for _, row := range pending {
		if _, seen := byPlugin[row.PluginID]; !seen {
			order = append(order, row.PluginID)
		}
		granted := allowed[row.PluginID+":"+row.Capability]
		if err := s.store.SetPluginCapability(r.Context(), row.PluginID, row.Capability, granted); err != nil {
			s.logger.Warn("save capability decision", "plugin", row.PluginID,
				"capability", row.Capability, "error", err)
			s.redirect(w, r, "", "保存授权决定失败")
			return
		}
		byPlugin[row.PluginID] = append(byPlugin[row.PluginID],
			decisionLabel(row.Capability, granted))
	}
	for _, pluginID := range order {
		_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.permissions.approve",
			pluginID, strings.Join(byPlugin[pluginID], " "))
	}
	s.redirect(w, r, "已确认授权", "")
}

// handlePluginCapabilityUpdate switches one service on or off from the plugin
// card. The change applies immediately: the runtime reads the database on every
// delivery and every call.
func (s *Server) handlePluginCapabilityUpdate(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	capability := strings.TrimSpace(r.FormValue("capability"))
	if !s.pluginRequested(r.Context(), pluginID, capability) {
		s.redirect(w, r, "", "该插件没有申请这项宿主服务")
		return
	}
	granted := r.FormValue("granted") == "1"
	if err := s.store.SetPluginCapability(r.Context(), pluginID, capability, granted); err != nil {
		s.logger.Warn("update capability", "plugin", pluginID, "capability", capability, "error", err)
		s.redirect(w, r, "", "保存授权变更失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.permissions.update",
		pluginID, decisionLabel(capability, granted))
	s.redirect(w, r, "已更新宿主服务授权", "")
}

// handlePluginCapabilitiesRevoke denies every service of one plugin at once.
func (s *Server) handlePluginCapabilitiesRevoke(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	if pluginID == "" {
		s.redirect(w, r, "", "缺少插件 ID")
		return
	}
	changed, err := s.store.RevokePluginCapabilities(r.Context(), pluginID)
	if err != nil {
		s.logger.Warn("revoke capabilities", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "全部撤销失败")
		return
	}
	names := make([]string, 0, len(changed))
	for _, item := range changed {
		names = append(names, item.Capability)
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.permissions.revoke_all",
		pluginID, strings.Join(names, " "))
	s.redirect(w, r, "已全部撤销", "")
}

// pluginRequested reports whether the plugin actually declared this service.
func (s *Server) pluginRequested(ctx context.Context, pluginID, capability string) bool {
	if pluginID == "" || capability == "" {
		return false
	}
	rows, err := s.store.ListPluginCapabilities(ctx, pluginID)
	if err != nil {
		return false
	}
	for _, row := range rows {
		if row.Capability == capability {
			return true
		}
	}
	return false
}

func decisionLabel(capability string, granted bool) string {
	if granted {
		return capability + "=允许"
	}
	return capability + "=拒绝"
}

// loadPluginSettings builds the settings form of every plugin card. The schema
// comes from the manifest through the plugin source; the values come from the
// host configuration table. Secret values are never read back into the page.
func (s *Server) loadPluginSettings(ctx context.Context, plugins []PluginView) {
	for index := range plugins {
		plugin := &plugins[index]
		fields := parseSettingsSchema(plugin.SettingsSchema)
		plugin.SettingsFields = nil
		plugin.SettingsComplex = nil
		plugin.SettingsUnsupported = nil
		if len(fields) == 0 {
			plugin.HasSettings = len(plugin.SettingsSchema) > 0
			continue
		}
		stored := map[string]json.RawMessage{}
		if raw, err := s.store.PluginConfigValues(ctx, plugin.ID); err != nil {
			s.logger.Warn("load plugin settings", "plugin", plugin.ID, "error", err)
		} else if len(raw) > 0 {
			_ = json.Unmarshal(raw, &stored)
		}
		for _, name := range settingsFieldNames(fields) {
			field := fields[name]
			view := SettingsFieldView{
				Name:        name,
				Label:       labelFor(name, field),
				Description: field.Description,
				Kind:        fieldKind(field),
				Secret:      isSecretField(field),
			}
			if view.MaxLength = 512; field.MaxLength != nil && *field.MaxLength > 0 && *field.MaxLength < 512 {
				view.MaxLength = *field.MaxLength
			}
			value, hasValue := stored[name]
			view.HasValue = hasValue
			switch view.Kind {
			case fieldArray, fieldObject:
				complex := SettingsComplexView{
					Name: name, Label: view.Label, Description: view.Description,
					Kind: view.Kind, SchemaJSON: compactJSON(field.Raw),
				}
				if isSecretField(field) {
					// Nested secrets are not supported in this version.
					complex.Unsupported = true
					plugin.SettingsComplex = append(plugin.SettingsComplex, complex)
					continue
				}
				switch {
				case hasValue && len(value) > 0:
					complex.JSON = compactJSON(value)
				case len(field.Default) > 0:
					complex.JSON = compactJSON(field.Default)
				case view.Kind == fieldArray:
					complex.JSON = "[]"
				default:
					complex.JSON = "{}"
				}
				plugin.SettingsComplex = append(plugin.SettingsComplex, complex)
				continue
			case fieldUnsupported:
				plugin.SettingsUnsupported = append(plugin.SettingsUnsupported, view.Label)
				continue
			case fieldBoolean:
				view.Checked = formatFieldValue(value) == "true"
				if !hasValue && len(field.Default) > 0 {
					view.Checked = formatFieldValue(field.Default) == "true"
				}
			case fieldNumber, fieldInteger:
				view.Number = view.Kind == fieldNumber
				view.Integer = view.Kind == fieldInteger
				view.Step = "any"
				if view.Integer {
					view.Step = "1"
				}
				if field.Minimum != nil {
					view.Min = formatFloat(*field.Minimum)
				}
				if field.Maximum != nil {
					view.Max = formatFloat(*field.Maximum)
				}
				view.Value = formatFieldValue(value)
				if !hasValue && len(field.Default) > 0 {
					view.Value = formatFieldValue(field.Default)
				}
			case fieldEnum:
				view.Options = enumOptions(field.Enum)
				view.Value = formatFieldValue(value)
				if !hasValue && len(field.Default) > 0 {
					view.Value = formatFieldValue(field.Default)
				}
			default:
				if view.Secret {
					// The stored secret never reaches the browser.
					view.Value = ""
				} else {
					view.Value = formatFieldValue(value)
					if !hasValue && len(field.Default) > 0 {
						view.Value = formatFieldValue(field.Default)
					}
				}
			}
			plugin.SettingsFields = append(plugin.SettingsFields, view)
		}
		plugin.HasSettings = true
	}
}

// compactJSON renders a stored value or schema as one line for a hidden input
// or textarea. Invalid JSON is returned as-is so the template still escapes it.
func compactJSON(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var buffer bytes.Buffer
	if err := json.Compact(&buffer, raw); err != nil {
		return string(raw)
	}
	return buffer.String()
}

func labelFor(name string, field schemaField) string {
	if title := strings.TrimSpace(field.Title); title != "" {
		return title
	}
	return name
}

func enumOptions(values []any) []string {
	options := make([]string, 0, len(values))
	for _, value := range values {
		options = append(options, fmt.Sprintf("%v", value))
	}
	return options
}

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}
