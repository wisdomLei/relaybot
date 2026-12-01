// Package directory resolves user-facing chat names to stable conversation
// IDs. It is channel-neutral: the adapter supplies the ID syntax policy, while
// the matching algorithm reads the local conversation and contact cache.
//
// The host command handler and the permission page depend on this package, so
// neither has to import an adapter to validate or resolve a group.
package directory

import (
	"context"
	"strings"

	"relaybot/internal/store"
)

// Group is one resolved group.
type Group struct {
	ID    string
	Title string
}

// LookupError reports a name that matched zero or several groups. Matches is
// nil for "not found" and non-empty for "ambiguous", so callers can render a
// numbered list without a second query.
type LookupError struct {
	Query   string
	Matches []Group
}

func (e *LookupError) Error() string {
	if len(e.Matches) == 0 {
		return "未找到群「" + e.Query + "」"
	}
	return "群「" + e.Query + "」存在多个匹配"
}

// IDPolicy is the only channel-specific piece of group identification: which
// strings are group IDs and how an entered ID is normalized.
type IDPolicy interface {
	NormalizeGroupID(value string) string
	IsGroupID(value string) bool
	// IsMemberID reports whether a bare token is an account ID rather than a
	// display name. Host commands use it after name lookup finds nothing.
	IsMemberID(value string) bool
}

// Resolver validates group IDs and resolves names for the admin panel and host
// commands.
type Resolver interface {
	NormalizeGroupID(value string) string
	IsGroupID(value string) bool
	IsMemberID(value string) bool
	ResolveGroup(ctx context.Context, query string) (Group, error)
}

// StoreResolver implements Resolver over the local SQLite cache.
type StoreResolver struct {
	store *store.Store
	ids   IDPolicy
}

// New builds a resolver. A nil policy means the host accepts IDs as entered
// and only resolves names; the composition root normally injects the policy of
// the installed adapter.
func New(st *store.Store, ids IDPolicy) *StoreResolver {
	return &StoreResolver{store: st, ids: ids}
}

func (r *StoreResolver) NormalizeGroupID(value string) string {
	if r == nil || r.ids == nil {
		return strings.TrimSpace(value)
	}
	return r.ids.NormalizeGroupID(value)
}

func (r *StoreResolver) IsGroupID(value string) bool {
	if r == nil || r.ids == nil {
		return strings.TrimSpace(value) != ""
	}
	return r.ids.IsGroupID(value)
}

func (r *StoreResolver) IsMemberID(value string) bool {
	if r == nil || r.ids == nil {
		return false
	}
	return r.ids.IsMemberID(value)
}

// ResolveGroup turns user input into one group ID.
//
// An explicit group ID is accepted as-is. Otherwise the query is matched
// against every locally cached group name: conversation title, contact remark,
// nickname and display name. Exact matches win over prefix matches, and any
// ambiguity is returned to the caller so it can list the candidates.
func (r *StoreResolver) ResolveGroup(ctx context.Context, query string) (Group, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return Group{}, &LookupError{Query: query}
	}
	if r != nil && r.ids != nil && r.ids.IsGroupID(query) {
		id := r.ids.NormalizeGroupID(query)
		return Group{ID: id, Title: groupTitle(ctx, r.store, id)}, nil
	}
	if r == nil || r.store == nil {
		return Group{}, &LookupError{Query: query}
	}
	infos, err := r.store.GroupInfos(ctx)
	if err != nil {
		return Group{}, err
	}
	var exact, prefix []Group
	seenExact := make(map[string]bool)
	seenPrefix := make(map[string]bool)
	for _, info := range infos {
		title := strings.TrimSpace(info.Title)
		if title == "" {
			title = info.ID
		}
		for _, name := range info.Names {
			if strings.EqualFold(name, query) {
				if !seenExact[info.ID] {
					seenExact[info.ID] = true
					exact = append(exact, Group{ID: info.ID, Title: title})
				}
				break
			}
		}
		for _, name := range info.Names {
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(query)) {
				if !seenPrefix[info.ID] {
					seenPrefix[info.ID] = true
					prefix = append(prefix, Group{ID: info.ID, Title: title})
				}
				break
			}
		}
	}
	matches := exact
	if len(matches) == 0 {
		matches = prefix
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return Group{}, &LookupError{Query: query}
	default:
		return Group{}, &LookupError{Query: query, Matches: matches}
	}
}

func groupTitle(ctx context.Context, st *store.Store, id string) string {
	if st == nil {
		return id
	}
	if conversation, found, err := st.GetConversation(ctx, id); err == nil && found {
		if title := strings.TrimSpace(conversation.Title); title != "" {
			return title
		}
	}
	return id
}
