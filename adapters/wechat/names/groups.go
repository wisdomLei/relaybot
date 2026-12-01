package names

import (
	"context"
	"strings"

	"relaybot/internal/store"
)

// GroupMatch is one group returned by a name lookup.
type GroupMatch struct {
	ID    string
	Title string
}

// GroupLookupError reports a name that matched zero or several groups. Matches
// is nil for "not found" and non-empty for "ambiguous", so callers can render a
// numbered list without a second query.
type GroupLookupError struct {
	Query   string
	Matches []GroupMatch
}

func (e *GroupLookupError) Error() string {
	if len(e.Matches) == 0 {
		return "未找到群「" + e.Query + "」"
	}
	return "群「" + e.Query + "」存在多个匹配"
}

// ResolveGroup turns user input into one group ID.
//
// An explicit "@chatroom" ID is accepted as-is. Otherwise the query is matched
// against every locally cached group name: conversation title, contact remark,
// nickname and display name. Exact matches win over prefix matches, and any
// ambiguity is returned to the caller so it can list the candidate IDs.
func ResolveGroup(ctx context.Context, st *store.Store, query string) (GroupMatch, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return GroupMatch{}, &GroupLookupError{Query: query}
	}
	if IsGroupID(query) {
		id := NormalizeGroupID(query)
		return GroupMatch{ID: id, Title: groupTitle(ctx, st, id)}, nil
	}
	infos, err := st.GroupInfos(ctx)
	if err != nil {
		return GroupMatch{}, err
	}
	var exact, prefix []GroupMatch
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
					exact = append(exact, GroupMatch{ID: info.ID, Title: title})
				}
				break
			}
		}
		for _, name := range info.Names {
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(query)) {
				if !seenPrefix[info.ID] {
					seenPrefix[info.ID] = true
					prefix = append(prefix, GroupMatch{ID: info.ID, Title: title})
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
		return GroupMatch{}, &GroupLookupError{Query: query}
	default:
		return GroupMatch{}, &GroupLookupError{Query: query, Matches: matches}
	}
}

func groupTitle(ctx context.Context, st *store.Store, id string) string {
	if conversation, found, err := st.GetConversation(ctx, id); err == nil && found {
		if title := strings.TrimSpace(conversation.Title); title != "" {
			return title
		}
	}
	return id
}
