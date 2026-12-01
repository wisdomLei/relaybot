package web

import (
	"context"
	"strings"

	"relaybot/internal/domain"
	"relaybot/internal/store"
)

// consoleNamer resolves conversation and sender display names for one render,
// using the contacts and room_members rows written while ingesting messages.
// Every lookup is cached per request and failures fall back to the raw ID.
type consoleNamer struct {
	ctx      context.Context
	store    *store.Store
	contacts map[string]string
	members  map[string]map[string]string
	scopes   map[string]string
}

func (s *Server) enrichConsoleNames(ctx context.Context, view *consoleView) {
	if s.store == nil {
		return
	}
	namer := &consoleNamer{
		ctx: ctx, store: s.store,
		contacts: make(map[string]string), members: make(map[string]map[string]string),
		scopes: make(map[string]string),
	}
	for index := range view.Scopes {
		scope := &view.Scopes[index]
		scope.Title = namer.scopeName(scope.ID, scope.ChatType, scope.Title)
	}
	for index := range view.Entries {
		entry := &view.Entries[index]
		entry.ScopeTitle = namer.scopeName(entry.Scope, entry.ChatType, entry.ScopeTitle)
		entry.SenderName = namer.senderName(entry.Scope, entry.ChatType, entry.SenderID, entry.SenderName)
	}
}

func (n *consoleNamer) scopeName(scope, chatType, stored string) string {
	scope = strings.TrimSpace(scope)
	stored = strings.TrimSpace(stored)
	if stored != "" && stored != scope {
		n.scopes[scope] = stored
		return stored
	}
	if name := n.scopes[scope]; name != "" {
		return name
	}
	if name := n.contactName(scope); name != "" {
		n.scopes[scope] = name
		return name
	}
	_ = chatType
	if scope == "" {
		return ""
	}
	return scope
}

func (n *consoleNamer) senderName(scope, chatType, senderID, stored string) string {
	senderID = strings.TrimSpace(senderID)
	stored = strings.TrimSpace(stored)
	if stored != "" && stored != senderID {
		return stored
	}
	if senderID == "" {
		return stored
	}
	if name := n.contactName(senderID); name != "" {
		return name
	}
	if chatType == domain.ChatGroup {
		if name := n.memberName(scope, senderID); name != "" {
			return name
		}
	}
	return senderID
}

func (n *consoleNamer) contactName(username string) string {
	username = strings.TrimSpace(username)
	if username == "" {
		return ""
	}
	if name, ok := n.contacts[username]; ok {
		return name
	}
	name := ""
	if n.store != nil {
		if display, _, found, err := n.store.Contact(n.ctx, username); err == nil && found {
			name = strings.TrimSpace(display)
		}
	}
	n.contacts[username] = name
	return name
}

func (n *consoleNamer) memberName(roomID, username string) string {
	roomID = strings.TrimSpace(roomID)
	username = strings.TrimSpace(username)
	if roomID == "" || username == "" {
		return ""
	}
	cache, ok := n.members[roomID]
	if !ok {
		cache = make(map[string]string)
		n.members[roomID] = cache
		if n.store != nil {
			if list, err := n.store.ListRoomMembers(n.ctx, roomID); err == nil {
				for _, member := range list {
					if name := strings.TrimSpace(member.Name); member.ID != "" && name != "" {
						cache[member.ID] = name
					}
				}
			}
		}
	}
	return cache[username]
}
