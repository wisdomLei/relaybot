// Package perm models the host-side role hierarchy and answers one question:
// may this member perform this action in this scope?
//
// Roles nest from broad to narrow: owner > admin > group admin > plugin admin.
// A role is never enough on its own; every action also carries a scope (which
// group, which plugin), and Can checks both together. The pure Can function is
// the single source of truth so the command surface, the web panel and the
// tests cannot drift apart.
package perm

import (
	"context"
	"sort"
	"strings"

	"relaybot/internal/store"
)

type Role string

const (
	RoleOwner       Role = "owner"
	RoleAdmin       Role = "admin"
	RoleGroupAdmin  Role = "group-admin"
	RolePluginAdmin Role = "plugin-admin"
)

type Action string

const (
	// ActionPluginToggle installs/enables/disables a plugin globally. Owner only.
	ActionPluginToggle Action = "plugin.toggle"
	// ActionOwnerManage edits owner_ids. Owner only.
	ActionOwnerManage Action = "owner.manage"
	// ActionAdminManage grants or revokes the global admin role. Owner only.
	ActionAdminManage Action = "admin.manage"
	// ActionSystemPolicy edits the plugin-wide default policy (group_id "").
	ActionSystemPolicy Action = "policy.system"
	// ActionGroupPolicy edits a group's policy or ACL for one plugin.
	ActionGroupPolicy Action = "policy.group"
	// ActionGroupAdmin grants or revokes the group admin role.
	ActionGroupAdmin Action = "group-admin.manage"
	// ActionPluginAdmin grants or revokes a plugin admin grant.
	ActionPluginAdmin Action = "plugin-admin.manage"
)

// Scope names the group and plugin an action applies to. An empty GroupID on
// ActionGroupPolicy means the plugin-wide default; an empty PluginID means any
// plugin in that group (only group admins and above may use it).
type Scope struct {
	GroupID  string
	PluginID string
}

// Identity is one member's resolved roles. GroupID is the group conversation
// the member is speaking in, or "" in a private chat. Groups and Plugins only
// contain grants that are legal in that context: inside a group they are
// limited to that group, so a group admin cannot reach another group's config.
type Identity struct {
	UserID  string
	Owner   bool
	Admin   bool
	GroupID string
	Groups  map[string]bool
	Plugins map[string]map[string]bool
}

func (i Identity) GroupAdmin(groupID string) bool {
	groupID = strings.TrimSpace(groupID)
	return groupID != "" && i.Groups[groupID]
}

func (i Identity) PluginAdmin(groupID, pluginID string) bool {
	groupID = strings.TrimSpace(groupID)
	pluginID = strings.TrimSpace(pluginID)
	if groupID == "" || pluginID == "" {
		return false
	}
	return i.Plugins[groupID][pluginID]
}

// HasRole reports whether the member has any management role at all.
func (i Identity) HasRole() bool {
	if i.Owner || i.Admin || len(i.Groups) > 0 {
		return true
	}
	for _, plugins := range i.Plugins {
		if len(plugins) > 0 {
			return true
		}
	}
	return false
}

// Roles returns the role names held for the given group, for display.
func (i Identity) Roles(groupID string) []Role {
	var roles []Role
	if i.Owner {
		roles = append(roles, RoleOwner)
	}
	if i.Admin {
		roles = append(roles, RoleAdmin)
	}
	if i.GroupAdmin(groupID) {
		roles = append(roles, RoleGroupAdmin)
	}
	if i.Plugins[strings.TrimSpace(groupID)] != nil {
		roles = append(roles, RolePluginAdmin)
	}
	return roles
}

// Can is the whole capability matrix. It is deliberately pure: no store, no
// context, no hidden ordering. Every caller resolves an Identity first.
func Can(identity Identity, action Action, scope Scope) bool {
	group := strings.TrimSpace(scope.GroupID)
	plugin := strings.TrimSpace(scope.PluginID)
	switch action {
	case ActionPluginToggle, ActionOwnerManage, ActionAdminManage:
		// Global, and only the owner may do it. An admin exists to operate
		// plugins, not to grow the admin list.
		return identity.Owner
	case ActionSystemPolicy:
		// System default is not tied to a group; admins may set it.
		return identity.Owner || identity.Admin
	case ActionGroupPolicy:
		if group == "" {
			return identity.Owner || identity.Admin
		}
		if identity.Owner || identity.Admin {
			return true
		}
		if identity.GroupAdmin(group) {
			return true
		}
		return plugin != "" && identity.PluginAdmin(group, plugin)
	case ActionGroupAdmin:
		// Owner and admin only; a group admin cannot promote to their own level.
		return identity.Owner || identity.Admin
	case ActionPluginAdmin:
		if identity.Owner || identity.Admin {
			return true
		}
		// A group admin may hand out the narrow role inside their own group.
		return identity.GroupAdmin(group)
	}
	return false
}

// ParseIDs splits a comma/space separated wxid setting, matching the format of
// owner_ids and admin_ids. Chinese punctuation is accepted too.
func ParseIDs(raw string) map[string]bool {
	result := make(map[string]bool)
	for _, item := range strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', ' ', '\n', '\r', '\t', ';', '；':
			return true
		default:
			return false
		}
	}) {
		if item = strings.TrimSpace(item); item != "" {
			result[item] = true
		}
	}
	return result
}

// JoinIDs renders a set in the comma-separated setting format.
func JoinIDs(set map[string]bool) string {
	items := make([]string, 0, len(set))
	for item := range set {
		items = append(items, item)
	}
	sort.Strings(items)
	return strings.Join(items, ",")
}

// Resolver loads an identity from SQLite. Roles are read on every message; the
// plan explicitly trades a few indexed lookups for immediate revocation.
type Resolver struct {
	store *store.Store
}

func NewResolver(st *store.Store) *Resolver {
	return &Resolver{store: st}
}

func (r *Resolver) Resolve(ctx context.Context, senderID, groupID string) (Identity, error) {
	identity := Identity{
		UserID:  strings.TrimSpace(senderID),
		GroupID: strings.TrimSpace(groupID),
		Groups:  make(map[string]bool),
		Plugins: make(map[string]map[string]bool),
	}
	if identity.UserID == "" || r == nil || r.store == nil {
		return identity, nil
	}
	ownerIDs := ParseIDs(r.setting(ctx, "owner_ids"))
	if single := strings.TrimSpace(r.setting(ctx, "owner_wxid")); single != "" {
		ownerIDs[single] = true
	}
	identity.Owner = ownerIDs[identity.UserID]
	identity.Admin = ParseIDs(r.setting(ctx, "admin_ids"))[identity.UserID]

	groups, err := r.store.GroupAdminGroups(ctx, identity.UserID)
	if err != nil {
		return identity, err
	}
	for _, group := range groups {
		group = strings.TrimSpace(group)
		if group == "" {
			continue
		}
		if identity.GroupID != "" && group != identity.GroupID {
			continue
		}
		identity.Groups[group] = true
	}

	grants, err := r.store.PluginAdminGroups(ctx, identity.UserID)
	if err != nil {
		return identity, err
	}
	for _, grant := range grants {
		group := strings.TrimSpace(grant.GroupID)
		plugin := strings.TrimSpace(grant.PluginID)
		if group == "" || plugin == "" {
			continue
		}
		if identity.GroupID != "" && group != identity.GroupID {
			continue
		}
		if identity.Plugins[group] == nil {
			identity.Plugins[group] = make(map[string]bool)
		}
		identity.Plugins[group][plugin] = true
	}
	return identity, nil
}

func (r *Resolver) setting(ctx context.Context, key string) string {
	if r == nil || r.store == nil {
		return ""
	}
	value, _, err := r.store.GetSetting(ctx, key)
	if err != nil {
		return ""
	}
	return value
}
