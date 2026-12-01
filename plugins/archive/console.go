package main

import (
	"bytes"
	"context"
	"embed"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/golemwx/sdk/contact"

	"relaybot/internal/domain"
)

//go:embed console.tmpl
var consoleTemplateFS embed.FS

var consoleTemplate = template.Must(template.ParseFS(consoleTemplateFS, "console.tmpl"))

const consolePageSize = 24
const consoleQueryLimit = 4096

type consoleScreen struct {
	PluginID string

	Scopes []consoleScope
	Tags   []domain.AdminTag

	Entries []consoleEntry

	Scope  string
	Status string
	Tag    string

	ScopeLabel string
	Total      int
	AllCount   int
	Pending    int
	Approved   int
	Page       int
	Pages      int

	HrefAll      string
	HrefPending  string
	HrefApproved string
	PrevHref     string
	NextHref     string
	ResetHref    string
}

type consoleScope struct {
	ID       string
	Label    string
	ChatType string
	Selected bool
}

type consoleEntry struct {
	ID           string
	Status       string
	StatusLabel  string
	Tags         []string
	TagsLine     string
	ScopeID      string
	ScopeLabel   string
	SenderLabel  string
	Initial      string
	CreatedLabel string
	CreatedTitle string
	ThumbURL     string
	AssetURL     string
}

type consoleQuery struct {
	Scope  string
	Status string
	Tag    string
	Page   int
}

// renderConsole builds the HTML fragment for the plugin's own workbench. The
// host embeds it in a sandboxed iframe; all data used by the detail drawer is
// carried in data attributes so the inline script never needs to interpolate
// user content.
func (a *Archive) renderConsole(ctx context.Context, store *Store, rawQuery string) (string, error) {
	q := parseConsoleQuery(rawQuery)
	scopes := store.Scopes()
	names := newConsoleNames(ctx, a, scopes)

	screen := consoleScreen{
		PluginID: pluginID,
		Scope:    q.Scope,
		Status:   q.Status,
		Tag:      q.Tag,
		Page:     q.Page,
		Tags:     store.Tags(),
	}
	screen.ScopeLabel = "全部会话"
	if q.Scope != "" {
		screen.ScopeLabel = names.scopeLabel(q.Scope, "")
	}
	for _, scope := range scopes {
		screen.Scopes = append(screen.Scopes, consoleScope{
			ID: scope.ID, ChatType: scope.ChatType, Selected: scope.ID == q.Scope,
			Label: names.scopeLabel(scope.ID, scope.Title),
		})
		if q.Scope != "" && scope.ID != q.Scope {
			continue
		}
		screen.AllCount += scope.Pending + scope.Approved
		screen.Pending += scope.Pending
		screen.Approved += scope.Approved
	}

	entries := store.All(q.Scope, q.Status, q.Tag)
	screen.Total = len(entries)
	screen.Pages = pageCount(screen.Total, consolePageSize)
	if screen.Page > screen.Pages {
		screen.Page = screen.Pages
	}
	start := (screen.Page - 1) * consolePageSize
	end := start + consolePageSize
	if start > len(entries) {
		start = len(entries)
	}
	if end > len(entries) {
		end = len(entries)
	}
	for _, entry := range entries[start:end] {
		screen.Entries = append(screen.Entries, names.entryView(entry))
	}

	screen.HrefAll = consoleHref(q, q.Scope, "", q.Tag, 1)
	screen.HrefPending = consoleHref(q, q.Scope, statusPending, q.Tag, 1)
	screen.HrefApproved = consoleHref(q, q.Scope, statusApproved, q.Tag, 1)
	screen.ResetHref = consoleHref(q, "", "", "", 1)
	if screen.Page > 1 {
		screen.PrevHref = consoleHref(q, q.Scope, q.Status, q.Tag, screen.Page-1)
	}
	if screen.Page < screen.Pages {
		screen.NextHref = consoleHref(q, q.Scope, q.Status, q.Tag, screen.Page+1)
	}

	var buffer bytes.Buffer
	if err := consoleTemplate.Execute(&buffer, screen); err != nil {
		return "", fmt.Errorf("渲染工作台失败：%w", err)
	}
	return buffer.String(), nil
}

func parseConsoleQuery(raw string) consoleQuery {
	if len(raw) > consoleQueryLimit {
		raw = raw[:consoleQueryLimit]
	}
	values, _ := url.ParseQuery(raw)
	query := consoleQuery{
		Scope:  strings.TrimSpace(values.Get("scope")),
		Status: normalizeConsoleStatus(values.Get("status")),
		Tag:    strings.TrimSpace(values.Get("tag")),
		Page:   parseConsolePage(values.Get("page")),
	}
	if len(query.Scope) > 128 {
		query.Scope = ""
	}
	if len([]rune(query.Tag)) > 64 {
		query.Tag = ""
	}
	return query
}

func normalizeConsoleStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case statusPending:
		return statusPending
	case statusApproved:
		return statusApproved
	default:
		return ""
	}
}

func parseConsolePage(value string) int {
	page, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || page < 1 {
		return 1
	}
	if page > 10000 {
		return 10000
	}
	return page
}

func pageCount(total, pageSize int) int {
	if total <= 0 || pageSize <= 0 {
		return 1
	}
	return (total + pageSize - 1) / pageSize
}

func consoleHref(_ consoleQuery, scope, status, tag string, page int) string {
	values := url.Values{}
	if scope != "" {
		values.Set("scope", scope)
	}
	if status != "" {
		values.Set("status", status)
	}
	if tag != "" {
		values.Set("tag", tag)
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	encoded := values.Encode()
	if encoded == "" {
		return "?"
	}
	return "?" + encoded
}

func consoleAssetURL(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return "/plugins/" + pluginID + "/console/asset?" + url.Values{"path": {path}}.Encode()
}

// consoleNames resolves conversation and sender display names for one render.
// Every source is best-effort: a missing dev bridge implementation or a Core
// query failure falls back to the raw ID instead of failing the page.
type consoleNames struct {
	ctx      context.Context
	archive  *Archive
	rooms    map[string]string
	contacts map[string]string
	members  map[string]map[string]string
}

func newConsoleNames(ctx context.Context, archive *Archive, scopes []domain.AdminScope) *consoleNames {
	names := &consoleNames{
		ctx: ctx, archive: archive,
		rooms: make(map[string]string), contacts: make(map[string]string),
		members: make(map[string]map[string]string),
	}
	for _, scope := range scopes {
		if scope.Title != "" {
			names.rooms[scope.ID] = strings.TrimSpace(scope.Title)
		}
	}
	return names
}

func (n *consoleNames) scopeLabel(scope, stored string) string {
	stored = strings.TrimSpace(stored)
	if stored != "" && stored != scope {
		return stored
	}
	if name := n.roomName(scope); name != "" {
		return name
	}
	if name := n.contactName(scope); name != "" {
		return name
	}
	return scope
}

func (n *consoleNames) senderLabel(entry Entry) string {
	id := strings.TrimSpace(entry.SenderID)
	stored := strings.TrimSpace(entry.SenderName)
	if stored != "" && stored != id {
		return stored
	}
	if id == "" {
		return "未知成员"
	}
	if name := n.contactName(id); name != "" {
		return name
	}
	if entry.ChatType == domain.ChatGroup {
		if name := n.memberName(entry.Scope, id); name != "" {
			return name
		}
	}
	return id
}

func (n *consoleNames) roomName(scope string) string {
	if scope == "" {
		return ""
	}
	if name, ok := n.rooms[scope]; ok {
		return name
	}
	name := ""
	if n.archive != nil && n.archive.Host != nil && n.archive.Host.Rooms != nil {
		if room, err := n.archive.Host.Rooms.Get(n.ctx, scope); err == nil && room != nil {
			name = nonEmpty(strings.TrimSpace(room.Name), strings.TrimSpace(room.Remark))
		}
	}
	n.rooms[scope] = name
	return name
}

func (n *consoleNames) contactName(username string) string {
	if username == "" {
		return ""
	}
	if name, ok := n.contacts[username]; ok {
		return name
	}
	name := ""
	if n.archive != nil && n.archive.Host != nil && n.archive.Host.Contacts != nil {
		if person, err := n.archive.Host.Contacts.Find(n.ctx, contact.Selector(username)); err == nil && person != nil {
			name = nonEmpty(strings.TrimSpace(person.Nickname), strings.TrimSpace(person.Remark))
		}
	}
	n.contacts[username] = name
	return name
}

func (n *consoleNames) memberName(room, username string) string {
	if room == "" || username == "" {
		return ""
	}
	cache, ok := n.members[room]
	if !ok {
		cache = make(map[string]string)
		n.members[room] = cache
		if n.archive != nil && n.archive.Host != nil && n.archive.Host.Rooms != nil {
			if list, err := n.archive.Host.Rooms.Members(n.ctx, room); err == nil {
				for _, member := range list {
					name := nonEmpty(strings.TrimSpace(member.DisplayName), strings.TrimSpace(member.Nickname))
					if member.Username != "" && name != "" {
						cache[member.Username] = name
					}
				}
			}
		}
	}
	return cache[username]
}

func (n *consoleNames) entryView(entry Entry) consoleEntry {
	view := consoleEntry{
		ID: entry.ID, Status: entry.Status, ScopeID: entry.Scope,
		Tags:         append([]string(nil), entry.Tags...),
		TagsLine:     strings.Join(entry.Tags, " "),
		ScopeLabel:   n.scopeLabel(entry.Scope, entry.ScopeTitle),
		SenderLabel:  n.senderLabel(entry),
		CreatedLabel: consoleRelative(entry.CreatedAt),
		CreatedTitle: entry.CreatedAt.Local().Format("2006-01-02 15:04:05"),
		AssetURL:     consoleAssetURL(entry.ImageBlob),
	}
	switch entry.Status {
	case statusApproved:
		view.StatusLabel = "已入库"
	case statusPending:
		view.StatusLabel = "待审批"
	default:
		view.StatusLabel = "已拒绝"
	}
	if entry.ThumbBlob != "" {
		view.ThumbURL = consoleAssetURL(entry.ThumbBlob)
	} else {
		view.ThumbURL = view.AssetURL
	}
	view.Initial = consoleInitial(view.SenderLabel)
	return view
}

func consoleInitial(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(value)
	return string(r)
}

func consoleRelative(at time.Time) string {
	if at.IsZero() {
		return ""
	}
	delta := time.Since(at)
	switch {
	case delta < 0:
		return "刚刚"
	case delta < time.Minute:
		return "刚刚"
	case delta < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(delta.Minutes()))
	case delta < 24*time.Hour:
		return fmt.Sprintf("%d 小时前", int(delta.Hours()))
	case delta < 48*time.Hour:
		return "昨天"
	case delta < 7*24*time.Hour:
		return fmt.Sprintf("%d 天前", int(delta.Hours()/24))
	default:
		return at.Local().Format("2006-01-02")
	}
}
