package wechat

import (
	"strings"

	"relaybot/adapters/wechat/names"
	"relaybot/internal/directory"
)

// GroupIDs implements directory.IDPolicy with WeChat's chatroom ID syntax. The
// host validates and normalizes group IDs through this policy instead of
// importing the adapter.
var _ directory.IDPolicy = GroupIDs{}

type GroupIDs struct{}

func (GroupIDs) NormalizeGroupID(value string) string { return names.NormalizeGroupID(value) }

func (GroupIDs) IsGroupID(value string) bool { return names.IsGroupID(value) }

// IsMemberID recognizes WeChat account IDs. Custom WeChat usernames without
// the wxid_ prefix are still resolved through the contact cache first.
func (GroupIDs) IsMemberID(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "wxid_")
}
