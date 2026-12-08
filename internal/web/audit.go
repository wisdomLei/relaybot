package web

import (
	"net/http"
	"strings"

	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/store"
)

const auditPageLimit = 200

// handleAudit renders the newest audit rows. The page is read-only and capped:
// older rows stay reachable through the data viewer. Message bodies, tokens and
// credentials are never written to the audit table in the first place.
func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "审计")
	query := r.URL.Query()
	actor := strings.TrimSpace(query.Get("actor"))
	action := strings.TrimSpace(query.Get("action"))
	search := strings.TrimSpace(query.Get("q"))
	data.AuditActor = actor
	data.AuditAction = action
	data.AuditQuery = search

	events, err := s.store.ListAudit(r.Context(), 500)
	if err != nil {
		data.Error = s.publicError(err)
	}
	filtered := make([]domain.AuditEvent, 0, len(events))
	for _, event := range events {
		if actor != "" && !containsFold(event.Actor, actor) {
			continue
		}
		if action != "" && !containsFold(event.Action, action) {
			continue
		}
		if search != "" && !containsFold(event.Subject, search) && !containsFold(event.Detail, search) {
			continue
		}
		filtered = append(filtered, event)
		if len(filtered) >= auditPageLimit {
			break
		}
	}
	data.AuditEvents = filtered
	s.render(w, "audit.html", data)
}

func containsFold(value, pattern string) bool {
	return strings.Contains(strings.ToLower(value), strings.ToLower(pattern))
}
