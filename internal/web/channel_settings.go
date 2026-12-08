package web

import (
	"net/http"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

// channelModeLabel describes the wake mode the engine applies to a channel.
// An empty setting means the engine's built-in default: groups need a wake
// condition and private chats only accept the owner.
func channelModeLabel(mode string) string {
	switch mode {
	case "owner":
		return "仅主人"
	case "addressed":
		return "需要唤醒"
	case "ambient":
		return "全部消息"
	default:
		return "默认"
	}
}

func validChannelMode(mode string) bool {
	switch mode {
	case "", "owner", "addressed", "ambient":
		return true
	}
	return false
}

// handleChannelOwner stores the platform account id allowed to run owner-only
// commands on this channel. Clearing the field removes the owner.
func (s *Server) handleChannelOwner(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	channelID := r.PathValue("channelId")
	if !s.channelRegistered(channelID) {
		s.redirect(w, r, "", "渠道不存在或未注册")
		return
	}
	owner := strings.TrimSpace(r.FormValue("owner"))
	if len(owner) > 128 {
		s.redirect(w, r, "", "渠道主人 ID 过长")
		return
	}
	key := "channel." + channelID + ".owner"
	var err error
	if owner == "" {
		err = s.store.DeleteSetting(r.Context(), key)
	} else {
		err = s.store.SetSetting(r.Context(), key, owner)
	}
	if err != nil {
		s.logger.Warn("save channel owner", "channel", channelID, "error", err)
		s.redirect(w, r, "", "保存渠道主人失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "channel.owner.update", channelID, owner)
	s.redirect(w, r, "已保存渠道主人", "")
}

// handleChannelMode stores the channel-level wake mode override. An empty
// value removes the override and restores the engine default.
func (s *Server) handleChannelMode(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	channelID := r.PathValue("channelId")
	if !s.channelRegistered(channelID) {
		s.redirect(w, r, "", "渠道不存在或未注册")
		return
	}
	mode := strings.TrimSpace(r.FormValue("mode"))
	if !validChannelMode(mode) {
		s.redirect(w, r, "", "未知的触发模式")
		return
	}
	key := "channel." + channelID + ".mode"
	var err error
	if mode == "" {
		err = s.store.DeleteSetting(r.Context(), key)
	} else {
		err = s.store.SetSetting(r.Context(), key, mode)
	}
	if err != nil {
		s.logger.Warn("save channel mode", "channel", channelID, "error", err)
		s.redirect(w, r, "", "保存触发模式失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "channel.mode.update", channelID, mode)
	s.redirect(w, r, "已保存触发模式", "")
}

// channelRegistered reports whether the adapter registered this channel right
// now. Settings for channels that do not exist are rejected instead of being
// written into keys nothing will ever read.
func (s *Server) channelRegistered(channelID string) bool {
	if channelID == "" {
		return false
	}
	for _, process := range s.adapterViews() {
		for _, view := range process.Channels {
			if view.ID == channelID {
				return true
			}
		}
	}
	return false
}
