package web

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

type accessChannelRow struct {
	ID        string
	Name      string
	Account   string
	Owner     string
	Mode      string
	ModeLabel string
}

type accessOverrideRow struct {
	ChannelID    string
	Conversation string
	Name         string
	Mode         string
	ModeLabel    string
}

// handleAccess renders the host-level wake rules. Channel defaults are read
// only here; their edit entry point is the channel block on the adapters page.
// Conversation overrides are stored as conversation.<scopedId>.mode.
func (s *Server) handleAccess(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "访问控制")
	settings, err := s.store.ListSettings(r.Context())
	if err != nil {
		data.Error = s.publicError(err)
	}

	for _, process := range s.adapterViews() {
		for _, view := range process.Channels {
			prefix := "channel." + view.ID + "."
			mode := strings.TrimSpace(settings[prefix+"mode"])
			data.AccessChannels = append(data.AccessChannels, accessChannelRow{
				ID: view.ID, Name: view.Name, Account: view.Account,
				Owner: settings[prefix+"owner"], Mode: mode,
				ModeLabel: channelModeLabel(mode),
			})
		}
	}

	names := s.conversationNames(r.Context())
	for key, value := range settings {
		conversationID, ok := conversationModeKey(key)
		if !ok {
			continue
		}
		row := accessOverrideRow{Conversation: conversationID, Mode: value, ModeLabel: channelModeLabel(value)}
		row.ChannelID, _ = splitScopedConversation(conversationID)
		row.Name = names[conversationID]
		data.AccessOverrides = append(data.AccessOverrides, row)
	}
	sort.Slice(data.AccessOverrides, func(i, j int) bool {
		return data.AccessOverrides[i].Conversation < data.AccessOverrides[j].Conversation
	})

	data.AccessConvs = s.conversationOptions(r.Context())
	s.render(w, "access.html", data)
}

func (s *Server) handleAccessSave(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	channelID := strings.TrimSpace(r.FormValue("channel"))
	conversationID := strings.TrimSpace(r.FormValue("conversation"))
	mode := strings.TrimSpace(r.FormValue("mode"))
	if !s.channelRegistered(channelID) {
		s.redirect(w, r, "", "渠道不存在或未注册")
		return
	}
	if conversationID == "" || len(conversationID) > 200 {
		s.redirect(w, r, "", "请选择要覆盖的会话")
		return
	}
	if !strings.HasPrefix(conversationID, channelID+"/") {
		s.redirect(w, r, "", "所选会话不属于该渠道")
		return
	}
	if mode != "owner" && mode != "addressed" && mode != "ambient" {
		s.redirect(w, r, "", "未知的触发模式")
		return
	}
	if err := s.store.SetSetting(r.Context(), "conversation."+conversationID+".mode", mode); err != nil {
		s.logger.Warn("save conversation mode", "conversation", conversationID, "error", err)
		s.redirect(w, r, "", "保存会话覆盖失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "conversation.mode.set", conversationID, mode)
	s.redirect(w, r, "已保存会话覆盖", "")
}

func (s *Server) handleAccessDelete(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	conversationID := strings.TrimSpace(r.FormValue("conversation"))
	if conversationID == "" || len(conversationID) > 200 {
		s.redirect(w, r, "", "缺少会话 ID")
		return
	}
	if err := s.store.DeleteSetting(r.Context(), "conversation."+conversationID+".mode"); err != nil {
		s.logger.Warn("delete conversation mode", "conversation", conversationID, "error", err)
		s.redirect(w, r, "", "删除会话覆盖失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "conversation.mode.delete", conversationID, "")
	s.redirect(w, r, "已删除会话覆盖", "")
}

// conversationOptions lists known conversations for the scope pickers.
func (s *Server) conversationOptions(ctx context.Context) []messageOption {
	options, err := s.store.MessageConversationOptions(ctx, 500)
	if err != nil {
		return nil
	}
	result := make([]messageOption, 0, len(options))
	for _, option := range options {
		title := option.Name
		if title == "" {
			title = option.ID
		}
		result = append(result, messageOption{
			ID: option.ID, Title: title, Search: option.ID + " " + title,
		})
	}
	return result
}

// conversationNames maps scoped conversation ids to display names.
func (s *Server) conversationNames(ctx context.Context) map[string]string {
	options, err := s.store.MessageConversationOptions(ctx, 500)
	if err != nil {
		return nil
	}
	names := make(map[string]string, len(options))
	for _, option := range options {
		names[option.ID] = option.Name
	}
	return names
}

// conversationModeKey extracts the scoped conversation id from a settings key.
func conversationModeKey(key string) (string, bool) {
	if !strings.HasPrefix(key, "conversation.") || !strings.HasSuffix(key, ".mode") {
		return "", false
	}
	value := strings.TrimSuffix(strings.TrimPrefix(key, "conversation."), ".mode")
	return value, value != ""
}

// splitScopedConversation splits "<channelId>/<nativeId>" at the first slash.
func splitScopedConversation(conversationID string) (string, string) {
	channelID, nativeID, ok := strings.Cut(conversationID, "/")
	if !ok {
		return "", conversationID
	}
	return channelID, nativeID
}
