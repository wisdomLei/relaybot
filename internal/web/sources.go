package web

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/sdk/channel"
)

// ServiceView is one external page an adapter or plugin registered. The panel
// only links to it; pages open in a new browser tab, never in an iframe.
type ServiceView struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// AdapterChannelView is one channel an adapter process registered, merged with
// the last account state the adapter reported.
type AdapterChannelView struct {
	ID          string `json:"id"`
	Name        string `json:"name,omitempty"`
	AccountID   string `json:"accountId,omitempty"`
	AccountName string `json:"accountName,omitempty"`
	Account     string `json:"account,omitempty"`
	Owner       string `json:"owner,omitempty"`
	// OwnerOptions are the selectable candidates for the owner picker. They are
	// convenience, not a constraint: the picker keeps a free-text fallback, so
	// an unknown or legacy id is still postable. Never exported to the status
	// API, which is polled every 10 seconds.
	OwnerOptions []ownerOption `json:"-"`
	Mode         string        `json:"mode,omitempty"`
	ModeLabel    string        `json:"modeLabel,omitempty"`
	LoginModes   []string      `json:"loginModes,omitempty"`
	Services     []ServiceView `json:"services,omitempty"`
	State        string        `json:"state,omitempty"`
	StateLabel   string        `json:"stateLabel"`
	Reason       string        `json:"reason,omitempty"`
	Since        time.Time     `json:"since,omitempty"`
}

// ownerOption is one selectable channel owner candidate on the adapters page.
type ownerOption struct {
	ID     string
	Title  string
	Search string
}

// channelOwnerOptions lists who could own this channel: the channel's known
// contacts and message senders, plus every owner already stored on any
// channel. The current owner is always in that set, so it is always offered.
// Best effort throughout: a failing candidate source is skipped, never fatal.
func (s *Server) channelOwnerOptions(ctx context.Context, channelID string) []ownerOption {
	if channelID == "" {
		return nil
	}
	var result []ownerOption
	seen := make(map[string]bool)
	add := func(id, name string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		// A channel's stored ids are usually scoped (<channelId>/<nativeId>);
		// the native part is the more useful label. The full id still searches.
		display := id
		if strings.HasPrefix(id, channelID+"/") {
			display = strings.TrimPrefix(id, channelID+"/")
		}
		title := name
		if title == "" {
			title = display
		}
		result = append(result, ownerOption{
			ID: id, Title: title, Search: strings.TrimSpace(title + " " + id),
		})
	}
	if contacts, err := s.store.ContactOptions(ctx, 500); err == nil {
		for _, contact := range contacts {
			if strings.HasPrefix(contact.ID, channelID+"/") {
				add(contact.ID, contact.Name)
			}
		}
	}
	if senders, err := s.store.MessageSenderOptions(ctx, 500); err == nil {
		for _, sender := range senders {
			if strings.HasPrefix(sender.ID, channelID+"/") {
				add(sender.ID, sender.Name)
			}
		}
	}
	if settings, err := s.store.ListSettings(ctx); err == nil {
		for key, owner := range settings {
			if strings.HasPrefix(key, "channel.") && strings.HasSuffix(key, ".owner") && owner != "" {
				add(owner, "")
			}
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Title != result[j].Title {
			return result[i].Title < result[j].Title
		}
		return result[i].ID < result[j].ID
	})
	return result
}

// AdapterProcessView is one adapter process. A process owns one card in the
// panel and may serve several channels.
type AdapterProcessView struct {
	ID          string               `json:"id"`
	DisplayName string               `json:"displayName"`
	Version     string               `json:"version,omitempty"`
	Remote      string               `json:"remote,omitempty"`
	Since       time.Time            `json:"since,omitempty"`
	Services    []ServiceView        `json:"services,omitempty"`
	Channels    []AdapterChannelView `json:"channels,omitempty"`
	// Installation state, merged by manifest id. Installed means an adapter
	// package record exists; InstallConflict is set when the live manifest
	// version differs from the installed package version.
	Installed        bool   `json:"installed"`
	InstalledVersion string `json:"installedVersion,omitempty"`
	Managed          bool   `json:"managed"`
	Autostart        bool   `json:"autostart"`
	CanStart         bool   `json:"canStart"`
	InstallConflict  string `json:"installConflict,omitempty"`
	// Running is true when the runner reports a live process or the adapter has
	// registered; Registered is true only for an extension-protocol session.
	// A process that is up but not yet registered is shown as starting.
	Running    bool `json:"running"`
	Registered bool `json:"registered"`
	ProcessPID int  `json:"pid,omitempty"`
}

// ToolView is one plugin tool declared in its manifest.
type ToolView struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// PluginPageView is one page a plugin registered. Available is false while the
// plugin is offline, its URL is empty, or the host marked the row unavailable;
// the card greys it out instead of removing it.
type PluginPageView struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Icon      string `json:"icon,omitempty"`
	URL       string `json:"url,omitempty"`
	Available bool   `json:"available"`
}

// ToolGrantToolView is one caller tool and whether this callee granted it.
type ToolGrantToolView struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Granted     bool   `json:"granted"`
}

// ToolGrantCallerView groups the tools of one calling plugin. Whole is true
// when every tool that exists right now is granted; a tool added later starts
// ungranted even if Whole was true.
type ToolGrantCallerView struct {
	CallerID   string               `json:"callerId"`
	CallerName string               `json:"callerName"`
	Tools      []ToolGrantToolView  `json:"tools"`
	Whole      bool                 `json:"whole"`
}

// PluginScopeView is one conversation in a plugin's access list.
type PluginScopeView struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// PluginView is one online plugin session.
type PluginView struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"displayName"`
	Version     string   `json:"version,omitempty"`
	Trigger     string   `json:"trigger,omitempty"`
	Events      []string `json:"events,omitempty"`
	Observers   bool     `json:"observers"`
	AccessMode  string   `json:"accessMode"`
	AccessLabel string   `json:"accessLabel"`
	// DataScope/SendScope are the granted host-service scopes. Conversation
	// delivery access (AccessMode) is separate: a plugin may receive a group
	// without being allowed to read all history, or the other way round.
	DataScope          string `json:"dataScope"`
	DataScopeLabel     string `json:"dataScopeLabel"`
	SendScope          string `json:"sendScope"`
	SendScopeLabel     string `json:"sendScopeLabel"`
	RequestedDataScope string `json:"requestedDataScope,omitempty"`
	RequestedSendScope string `json:"requestedSendScope,omitempty"`
	DataScopePending   bool   `json:"dataScopePending"`
	SendScopePending   bool   `json:"sendScopePending"`
	// Installation state. Managed means an installed package record exists;
	// InstallConflict is set when the running manifest version differs from the
	// installed version.
	Installed        bool   `json:"installed"`
	InstalledVersion string `json:"installedVersion,omitempty"`
	Managed          bool   `json:"managed"`
	Autostart        bool   `json:"autostart"`
	CanStart         bool   `json:"canStart"`
	InstallConflict  string `json:"installConflict,omitempty"`
	// Running/Registered distinguish a live runner process from a completed
	// extension registration; see AdapterProcessView.
	Running    bool `json:"running"`
	Registered bool `json:"registered"`
	ProcessPID int  `json:"pid,omitempty"`
	// Runtime/Engine come from the installation record: "script"/"js" for a
	// script plugin, empty for a process plugin or an external process.
	Runtime      string            `json:"runtime,omitempty"`
	Engine       string            `json:"engine,omitempty"`
	Tools        []ToolView        `json:"tools,omitempty"`
	AccessScopes []PluginScopeView `json:"accessScopes,omitempty"`
	HasSettings  bool              `json:"hasSettings"`
	// PendingPermissions counts the host services a plugin asked for and the
	// administrator has not decided on yet. The panel uses it to notice a new
	// authorisation prompt; the real value is filled in by the runtime source.
	PendingPermissions int `json:"pendingPermissions"`
	// Capabilities are the host services this plugin applied for, with the
	// administrator's decision on each one.
	Capabilities []CapabilityView `json:"capabilities,omitempty"`
	// SettingsSchema is the plugin's declared settings form, carried raw so the
	// panel decides which controls to render.
	SettingsSchema json.RawMessage `json:"settingsSchema,omitempty"`
	// SettingsFields are the rendered controls, SettingsUnsupported the labels
	// of the schema properties this panel cannot render.
	SettingsFields      []SettingsFieldView   `json:"settingsFields,omitempty"`
	SettingsComplex     []SettingsComplexView `json:"settingsComplex,omitempty"`
	SettingsUnsupported []string              `json:"settingsUnsupported,omitempty"`
	Since               time.Time             `json:"since,omitempty"`
	Services            []ServiceView         `json:"services,omitempty"`
	// Pages are loopback pages the plugin registered (pages v1). They are shown
	// in their own card section; an unavailable page stays visible but greyed.
	Pages []PluginPageView `json:"pages,omitempty"`
	// ToolGrants is the callee view of cross-plugin tool permissions: which
	// online plugin may call which of this plugin's tools.
	ToolGrants []ToolGrantCallerView `json:"toolGrants,omitempty"`
}

// HostView is the host's own runtime state. It carries no message traffic:
// the overview page reports whether things run, not what they processed.
type HostView struct {
	Version          string    `json:"version"`
	StartedAt        time.Time `json:"startedAt"`
	Uptime           string    `json:"uptime"`
	UptimeSeconds    int64     `json:"uptimeSeconds"`
	ListenAddr       string    `json:"listenAddr"`
	BindLAN          bool      `json:"bindLan"`
	ExtensionEnabled bool      `json:"extensionEnabled"`
}

// SetAdapterSource injects the live adapter process snapshot. The web layer
// merges in the channel states it already holds, so the source only needs
// registration identity and display data.
func (s *Server) SetAdapterSource(source func() []AdapterProcessView) {
	if s == nil {
		return
	}
	s.adapterSource = source
}

// SetPluginSource injects the live plugin snapshot.
func (s *Server) SetPluginSource(source func() []PluginView) {
	if s == nil {
		return
	}
	s.pluginSource = source
}

// SetSettingsPusher injects the delivery path for a plugin settings document.
// Saving in the panel pushes the values to the live session through it.
func (s *Server) SetSettingsPusher(pusher SettingsPusher) {
	if s == nil {
		return
	}
	s.settingsPusher = pusher
}

// PluginUninstaller stops a plugin and removes its host rows. The disposition
// decides what happens to the plugin data directory.
type PluginUninstaller func(ctx context.Context, pluginID, disposition string) error

// SetPluginUninstaller injects the runtime uninstall path.
func (s *Server) SetPluginUninstaller(uninstaller PluginUninstaller) {
	if s == nil {
		return
	}
	s.pluginUninstaller = uninstaller
}

// adapterViews returns the adapter processes with channel states filled in and
// names defaulted. The result is stable: processes by id, channels by id.
func (s *Server) adapterViews() []AdapterProcessView {
	if s == nil || s.adapterSource == nil {
		return nil
	}
	processes := s.adapterSource()
	result := make([]AdapterProcessView, 0, len(processes))
	for _, process := range processes {
		if process.ID == "" {
			continue
		}
		if process.DisplayName == "" {
			process.DisplayName = process.ID
		}
		// A view from the extension-protocol source is a registered session;
		// only the runner-only "starting" views appended later are not.
		process.Registered = true
		for index := range process.Channels {
			view := &process.Channels[index]
			if view.Name == "" {
				view.Name = view.ID
			}
			status, ok := s.channels.Get(channel.ChannelID(view.ID))
			if ok {
				view.State = string(status.State)
				view.StateLabel = channelStateLabel(status.State)
				view.Reason = status.Reason
				view.Since = status.Since
				if status.Account.ID != "" {
					view.AccountID = status.Account.ID
					view.AccountName = status.Account.Name
				}
			} else {
				view.StateLabel = channelStateLabel("")
			}
			view.Account = nonEmptyText(view.AccountName, view.AccountID)
		}
		sort.Slice(process.Channels, func(i, j int) bool {
			return process.Channels[i].ID < process.Channels[j].ID
		})
		result = append(result, process)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

// pluginViews returns the plugin snapshot with display names and access labels
// defaulted.
func (s *Server) pluginViews() []PluginView {
	if s == nil || s.pluginSource == nil {
		return nil
	}
	plugins := s.pluginSource()
	for index := range plugins {
		view := &plugins[index]
		// Sessions reported by the extension protocol are registered; the
		// runner-only "starting" views are appended later with Registered false.
		view.Registered = true
		if view.DisplayName == "" {
			view.DisplayName = view.ID
		}
		if view.AccessMode == "" {
			view.AccessMode = "blacklist"
		}
		if view.AccessLabel == "" {
			view.AccessLabel = accessModeLabel(view.AccessMode)
		}
	}
	sort.Slice(plugins, func(i, j int) bool { return plugins[i].ID < plugins[j].ID })
	return plugins
}

// loadPluginAccess replaces the manifest-declared mode with the host-side row
// and fills the conversation scope list. Plugins without a row keep their
// manifest declaration.
func (s *Server) loadPluginAccess(ctx context.Context, plugins []PluginView) {
	names := s.conversationNames(ctx)
	for index := range plugins {
		mode, scopes, found, err := s.store.PluginAccess(ctx, plugins[index].ID)
		if err != nil {
			s.logger.Warn("load plugin access", "plugin", plugins[index].ID, "error", err)
			continue
		}
		if found {
			plugins[index].AccessMode = mode
			plugins[index].AccessLabel = accessModeLabel(mode)
		}
		for _, scope := range scopes {
			plugins[index].AccessScopes = append(plugins[index].AccessScopes,
				PluginScopeView{ID: scope, Name: names[scope]})
		}
		state, found, err := s.store.PluginScopeState(ctx, plugins[index].ID)
		if err != nil {
			s.logger.Warn("load plugin scopes", "plugin", plugins[index].ID, "error", err)
			continue
		}
		if !found {
			state = store.PluginScopeState{DataScope: "scoped", SendScope: "scoped"}
		}
		plugins[index].DataScope = state.DataScope
		plugins[index].DataScopeLabel = scopeLabel(state.DataScope)
		plugins[index].SendScope = state.SendScope
		plugins[index].SendScopeLabel = scopeLabel(state.SendScope)
		plugins[index].RequestedDataScope = state.RequestedDataScope
		plugins[index].RequestedSendScope = state.RequestedSendScope
		plugins[index].DataScopePending = scopePending(state.RequestedDataScope, state.DataScope, state.ScopeDecidedAt)
		plugins[index].SendScopePending = scopePending(state.RequestedSendScope, state.SendScope, state.ScopeDecidedAt)
	}
}

func accessModeLabel(mode string) string {
	if mode == "whitelist" {
		return "白名单"
	}
	return "黑名单"
}

func scopeLabel(scope string) string {
	if scope == "all" {
		return "全部渠道"
	}
	return "仅会话名单"
}

// scopePending reports a manifest request for "all" that no administrator has
// decided on yet. A denial records ScopeDecidedAt too, so it does not resurface
// on every plugin registration.
func scopePending(requested, granted, decidedAt string) bool {
	return requested == "all" && granted != "all" && decidedAt == ""
}

// channelRowView is one row of the overview channel table. It joins the
// adapter's channel registration with the last reported account state.
type channelRowView struct {
	AdapterID   string
	AdapterName string
	ID          string
	Name        string
	Account     string
	State       string
	StateLabel  string
	Reason      string
	Since       time.Time
}

// dashboardChannels is the union of registered channels and channels that have
// reported a state. A registered channel with no event yet still appears, with
// an unknown state, so the overview never hides a live channel.
func (s *Server) dashboardChannels() []channelRowView {
	rows := make(map[string]channelRowView)
	for _, process := range s.adapterViews() {
		for _, view := range process.Channels {
			rows[view.ID] = channelRowView{
				AdapterID: process.ID, AdapterName: process.DisplayName,
				ID: view.ID, Name: view.Name,
				Account: nonEmptyText(view.AccountName, view.AccountID),
				State:   view.State, StateLabel: view.StateLabel,
				Reason: view.Reason, Since: view.Since,
			}
		}
	}
	if s != nil && s.channels != nil {
		for _, status := range s.channels.Snapshot() {
			id := string(status.ChannelID)
			row, ok := rows[id]
			if !ok {
				row = channelRowView{ID: id, Name: id}
			}
			row.Account = nonEmptyText(status.Account.Name, status.Account.ID)
			row.State = string(status.State)
			row.StateLabel = channelStateLabel(status.State)
			row.Reason = status.Reason
			row.Since = status.Since
			rows[id] = row
		}
	}
	result := make([]channelRowView, 0, len(rows))
	for _, row := range rows {
		result = append(result, row)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].AdapterID != result[j].AdapterID {
			return result[i].AdapterID < result[j].AdapterID
		}
		return result[i].ID < result[j].ID
	})
	return result
}

// channelOptions feeds the message page filter. It contains every channel the
// host currently knows about, named when the adapter supplied a name.
func (s *Server) channelOptions() []messageOption {
	rows := s.dashboardChannels()
	options := make([]messageOption, 0, len(rows))
	for _, row := range rows {
		title := row.Name
		if title == "" {
			title = row.ID
		}
		if row.Account != "" {
			title += " · " + row.Account
		}
		options = append(options, messageOption{
			ID: row.ID, Title: title, Search: row.ID + " " + title,
		})
	}
	return options
}

func (s *Server) hostView() HostView {
	if s == nil {
		return HostView{}
	}
	uptime := time.Since(s.startedAt)
	if s.startedAt.IsZero() {
		uptime = 0
	}
	return HostView{
		Version:          panelVersion,
		StartedAt:        s.startedAt,
		Uptime:           formatUptime(uptime),
		UptimeSeconds:    int64(uptime.Seconds()),
		ListenAddr:       s.cfg.ListenAddr,
		BindLAN:          s.cfg.BindLAN,
		ExtensionEnabled: s.extension != nil,
	}
}

func formatUptime(duration time.Duration) string {
	if duration <= 0 {
		return "—"
	}
	minutes := int(duration.Minutes())
	if minutes < 1 {
		return "不到 1 分钟"
	}
	days := minutes / (24 * 60)
	hours := (minutes / 60) % 24
	rest := minutes % 60
	switch {
	case days > 0:
		return strconv.Itoa(days) + " 天 " + strconv.Itoa(hours) + " 小时"
	case hours > 0:
		return strconv.Itoa(hours) + " 小时 " + strconv.Itoa(rest) + " 分钟"
	default:
		return strconv.Itoa(rest) + " 分钟"
	}
}
