// Package protocol defines the versioned wire format between the RelayBot host
// and extension processes (channel adapters and plugins).
//
// The host never dials an extension. An extension connects out to the host,
// registers a manifest, and then exchanges JSON frames over HTTP and SSE. This
// keeps extensions usable behind NAT and makes local subprocesses, developer
// machines and remote machines follow the same path.
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Version is the only protocol version this package implements. It is sent in
// the manifest and validated during registration; incompatible extensions are
// rejected instead of silently degraded.
const Version = "relaybot.ext/v1"

// FrameVersion is the version carried by every frame envelope.
const FrameVersion = 1

// Kind distinguishes the two extension points. They share registration,
// sessions and settings, but exchange different frames.
type Kind string

const (
	KindAdapter Kind = "adapter"
	KindPlugin  Kind = "plugin"
)

// Plugin conversation access modes. A plugin either only serves the listed
// conversations (whitelist) or serves everything except the listed ones
// (blacklist). Missing declaration means blacklist, the safer default.
const (
	AccessWhitelist = "whitelist"
	AccessBlacklist = "blacklist"
)

// Plugin data scopes. Delivery access (whitelist/blacklist) answers whether a
// conversation may wake the plugin; data and send scopes answer what the plugin
// may read and write through host services. A declaration is a request, not a
// grant: an administrator must approve "all".
const (
	ScopeScoped = "scoped"
	ScopeAll    = "all"
)

// AccessContribution is the plugin's declared conversation access mode and the
// data/send scopes it applies for. The conversation list itself is host-side
// configuration, not part of the manifest.
type AccessContribution struct {
	Mode      string `json:"mode,omitempty"`
	DataScope string `json:"dataScope,omitempty"`
	SendScope string `json:"sendScope,omitempty"`
}

// AccessMode returns the effective mode, defaulting to blacklist.
func (m Manifest) AccessMode() string {
	if m.Access != nil && strings.TrimSpace(m.Access.Mode) == AccessWhitelist {
		return AccessWhitelist
	}
	return AccessBlacklist
}

// DataScope returns the requested data scope, defaulting to scoped.
func (m Manifest) DataScope() string {
	if m.Access != nil && strings.TrimSpace(m.Access.DataScope) == ScopeAll {
		return ScopeAll
	}
	return ScopeScoped
}

// SendScope returns the requested send scope, defaulting to scoped.
func (m Manifest) SendScope() string {
	if m.Access != nil && strings.TrimSpace(m.Access.SendScope) == ScopeAll {
		return ScopeAll
	}
	return ScopeScoped
}

// Manifest is what an extension sends when it registers. It is a contract: the
// host validates outbound requests against Capabilities before they are sent.
type Manifest struct {
	Protocol       string                `json:"protocol"`
	Kind           Kind                  `json:"kind"`
	ID             string                `json:"id"`
	Version        string                `json:"version"`
	DisplayName    string                `json:"displayName,omitempty"`
	ExecutableHash string                `json:"executableHash,omitempty"`
	Channels       []ChannelDescriptor   `json:"channels,omitempty"`
	Events         []string              `json:"events,omitempty"`
	Capabilities   *Capabilities         `json:"capabilities,omitempty"`
	Commands       []CommandDescriptor   `json:"commands,omitempty"`
	Keywords       []string              `json:"keywords,omitempty"`
	WakeWords      []string              `json:"wakeWords,omitempty"`
	Settings       *SettingsContribution `json:"settings,omitempty"`
	// Access is a plugin's declared conversation access mode. Adapters leave it
	// empty; the host ignores it for adapter manifests.
	Access *AccessContribution `json:"access,omitempty"`
	// Services are external pages the extension process serves itself. The host
	// only links to them; it never embeds or proxies them.
	Services []ServiceDescriptor `json:"services,omitempty"`
	// Pages are loopback pages a plugin serves itself (pages v1). The host only
	// links to them and redirects; it never embeds or proxies them. Adapters
	// must leave this empty.
	Pages []PageDescriptor `json:"pages,omitempty"`

	// Trigger is a plugin's single dispatch trigger. Empty means the plugin is
	// observer-only. Global uniqueness is enforced by the host dispatch table.
	Trigger string `json:"trigger,omitempty"`
	// Tools are the tools a plugin exposes to the host and other plugins.
	Tools []ToolDescriptor `json:"tools,omitempty"`
	// Permissions are the host services a plugin applies for at registration.
	// Every name must be a known host service; the administrator decides each
	// one in the panel. An empty list means the plugin cannot call the host.
	Permissions []string `json:"permissions,omitempty"`
}

// HostServices is the complete v1 set of host services a plugin may request or
// call. It lives in the protocol package because it is part of the wire
// contract: a manifest naming anything else is rejected at registration.
var HostServices = map[string]bool{
	"history.query":    true,
	"history.get":      true,
	"media.read":       true,
	"media.put":        true,
	"message.send":     true,
	"message.recall":   true,
	"tools.list":       true,
	"tools.call":       true,
	"channels.list":    true,
	"capabilities.get": true,
}

// ToolDescriptor declares one plugin tool. InputSchema is JSON Schema; the host
// validates calls before forwarding them.
type ToolDescriptor struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

// ChannelDescriptor is one channel instance an adapter can serve. A single
// adapter process may register several (for example two accounts).
type ChannelDescriptor struct {
	ID      string            `json:"id"`
	Name    string            `json:"name,omitempty"`
	Account Account           `json:"account,omitempty"`
	Login   *LoginDescription `json:"login,omitempty"`
}

// LoginDescription lists the login flows an adapter offers for a channel. The
// host renders the form and forwards input; it does not manage the login
// session itself.
type LoginDescription struct {
	Methods []string `json:"methods,omitempty"`
}

// ServiceDescriptor is one external page an extension process serves. URLs are
// opened in a new browser tab, never in an iframe.
type ServiceDescriptor struct {
	ID    string `json:"id"`
	Title string `json:"title,omitempty"`
	URL   string `json:"url"`
}

// PageDescriptor is one loopback page a plugin serves itself. URL may be empty,
// meaning the page is declared but not currently offered. Title and URL are
// display-only: the host never embeds or proxies the page.
type PageDescriptor struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Icon  string `json:"icon,omitempty"`
	URL   string `json:"url,omitempty"`
}

// Pages v1 limits. They are part of the wire contract: the host rejects a
// manifest or a pages.update that exceeds them.
const (
	MaxPages          = 8
	MaxPageTitleRunes = 40
	MaxPageIconRunes  = 32
	MaxPageURLLength  = 2048
	// PageIDPattern is every page id: 1..32 characters, initial lowercase
	// letter or digit, then lowercase letters, digits, underscore or hyphen.
	PageIDPattern = `^[a-z0-9][a-z0-9_-]{0,31}$`
	// FeaturePagesV1 is advertised in RegisterResponse.Features when the host
	// accepts manifest pages and POST /v1/pages. Older hosts omit it, and
	// plugins must not use either without seeing the marker.
	FeaturePagesV1 = "pages.v1"
)

var pageID = regexp.MustCompile(PageIDPattern)

// PageRejection names one page that failed validation. The HTTP endpoint
// returns these so a plugin can fix the offending entries without guessing.
type PageRejection struct {
	Index  int    `json:"index"`
	ID     string `json:"id,omitempty"`
	Reason string `json:"reason"`
}

// ValidatePagesDetailed checks the pages v1 shape and returns every rejected
// entry: count, ids, titles, icons and the loopback URL rule. An empty result
// means the whole batch is acceptable.
func ValidatePagesDetailed(pages []PageDescriptor) []PageRejection {
	var rejected []PageRejection
	seen := make(map[string]bool, len(pages))
	for index, page := range pages {
		id := strings.TrimSpace(page.ID)
		if index >= MaxPages {
			rejected = append(rejected, PageRejection{Index: index, ID: id,
				Reason: fmt.Sprintf("at most %d pages are allowed", MaxPages)})
			continue
		}
		if !pageID.MatchString(id) {
			rejected = append(rejected, PageRejection{Index: index, ID: id,
				Reason: fmt.Sprintf("id must match %s", PageIDPattern)})
			continue
		}
		if seen[id] {
			rejected = append(rejected, PageRejection{Index: index, ID: id,
				Reason: "duplicate page id"})
			continue
		}
		seen[id] = true
		title := []rune(page.Title)
		if len(title) == 0 || len(title) > MaxPageTitleRunes {
			rejected = append(rejected, PageRejection{Index: index, ID: id,
				Reason: fmt.Sprintf("title must be 1-%d characters", MaxPageTitleRunes)})
			continue
		}
		if len([]rune(page.Icon)) > MaxPageIconRunes {
			rejected = append(rejected, PageRejection{Index: index, ID: id,
				Reason: fmt.Sprintf("icon must be at most %d characters", MaxPageIconRunes)})
			continue
		}
		if page.URL == "" {
			continue
		}
		if err := ValidatePageURL(page.URL); err != nil {
			rejected = append(rejected, PageRejection{Index: index, ID: id, Reason: err.Error()})
		}
	}
	return rejected
}

// ValidatePages is the error-returning form of ValidatePagesDetailed. It
// reports the first rejection, which is enough for manifest validation.
func ValidatePages(pages []PageDescriptor) error {
	rejected := ValidatePagesDetailed(pages)
	if len(rejected) == 0 {
		return nil
	}
	first := rejected[0]
	return fmt.Errorf("protocol: page %d %q: %s", first.Index, first.ID, first.Reason)
}

// ValidatePageURL enforces the loopback rule for plugin pages. Only http and
// https are accepted, the host must be exactly 127.0.0.1, localhost or ::1,
// and the URL may not carry credentials or control characters. The path,
// query and fragment are kept verbatim by the host.
func ValidatePageURL(raw string) error {
	if raw == "" {
		return errors.New("page url is empty")
	}
	if len(raw) > MaxPageURLLength {
		return fmt.Errorf("page url is longer than %d bytes", MaxPageURLLength)
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return errors.New("page url contains a control character")
		}
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("page url is invalid: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("page url must use http or https")
	}
	if parsed.User != nil {
		return errors.New("page url must not carry credentials")
	}
	host := strings.ToLower(parsed.Hostname())
	switch host {
	case "127.0.0.1", "localhost", "::1":
	default:
		return fmt.Errorf("page url host %q is not loopback", parsed.Hostname())
	}
	if port := parsed.Port(); port != "" {
		number, convErr := strconv.Atoi(port)
		if convErr != nil || number < 1 || number > 65535 {
			return fmt.Errorf("page url port %q is invalid", port)
		}
	}
	return nil
}

// PageURLTargetsHost reports whether the page URL addresses one of the given
// host listeners (for example the panel itself). Addresses may be host:port or
// full URLs. Loopback aliases are treated as one host so 127.0.0.1:8090,
// localhost:8090 and [::1]:8090 all match the same listener.
func PageURLTargetsHost(raw string, addresses []string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return false
	}
	targetHost, targetPort := pageEndpoint(parsed.Scheme, parsed.Host, "")
	if targetPort == "" {
		return false
	}
	for _, address := range addresses {
		address = strings.TrimSpace(address)
		if address == "" || strings.EqualFold(address, "auto") {
			continue
		}
		scheme := "http"
		hostPort := address
		if strings.Contains(address, "://") {
			self, parseErr := url.Parse(address)
			if parseErr != nil {
				continue
			}
			scheme = self.Scheme
			hostPort = self.Host
		}
		selfHost, selfPort := pageEndpoint(scheme, hostPort, "")
		if selfHost == targetHost && selfPort == targetPort {
			return true
		}
	}
	return false
}

// pageEndpoint normalizes a host and port into a comparable pair. Loopback
// aliases collapse to "loopback". An empty or default port is filled from the
// scheme.
func pageEndpoint(scheme, hostPort, fallbackPort string) (host, port string) {
	parsed := &url.URL{Host: hostPort}
	host = strings.ToLower(parsed.Hostname())
	port = parsed.Port()
	switch host {
	case "127.0.0.1", "localhost", "::1":
		host = "loopback"
	}
	if port == "" {
		port = fallbackPort
	}
	if port == "" {
		switch strings.ToLower(scheme) {
		case "https":
			port = "443"
		case "http":
			port = "80"
		}
	}
	return host, port
}

// ValidatePageFields rejects a pages array whose objects carry unknown fields.
// encoding/json ignores unknown members; a manifest must not silently drop a
// typo such as "colour". The host calls this on the raw registration body.
func ValidatePageFields(raw json.RawMessage) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("protocol: pages is not a JSON array: %w", err)
	}
	for index, item := range items {
		decoder := json.NewDecoder(bytes.NewReader(item))
		decoder.DisallowUnknownFields()
		var page PageDescriptor
		if err := decoder.Decode(&page); err != nil {
			return fmt.Errorf("protocol: page %d: %w", index, err)
		}
	}
	return nil
}

// CommandDescriptor describes a slash command contributed by a plugin.
type CommandDescriptor struct {
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases,omitempty"`
	Description string   `json:"description,omitempty"`
	Usage       string   `json:"usage,omitempty"`
}

// SettingsContribution is a declarative settings form. The host renders it; an
// extension never injects HTML into the admin panel.
type SettingsContribution struct {
	Schema json.RawMessage `json:"schema"`
}

// Capability is the wire form of channel.Capability.
type Capability struct {
	Support     string       `json:"support"`
	Reason      string       `json:"reason,omitempty"`
	Constraints *Constraints `json:"constraints,omitempty"`
}

// Constraints is the machine-readable half of a conditional capability.
type Constraints struct {
	MaxBytes             int64    `json:"maxBytes,omitempty"`
	MaxDuration          int      `json:"maxDuration,omitempty"`
	MaxSegments          int      `json:"maxSegments,omitempty"`
	MaxTargets           int      `json:"maxTargets,omitempty"`
	ChatTypes            []string `json:"chatTypes,omitempty"`
	MediaSources         []string `json:"mediaSources,omitempty"`
	Formats              []string `json:"formats,omitempty"`
	RequiresPublicURL    bool     `json:"requiresPublicUrl,omitempty"`
	RequiresPlatformRole string   `json:"requiresPlatformRole,omitempty"`
}

// Capabilities mirrors channel.Capabilities with stable JSON names.
type Capabilities struct {
	Send    SendCapabilities    `json:"send"`
	Receive ReceiveCapabilities `json:"receive"`
	Session SessionCapabilities `json:"session"`
	Manage  ManageCapabilities  `json:"manage"`
}

type SendCapabilities struct {
	Text        Capability `json:"text"`
	Mention     Capability `json:"mention"`
	Reply       Capability `json:"reply"`
	Image       Capability `json:"image"`
	File        Capability `json:"file"`
	Voice       Capability `json:"voice"`
	Video       Capability `json:"video"`
	PassThrough Capability `json:"passThrough"`
}

type ReceiveCapabilities struct {
	Text    Capability `json:"text"`
	Image   Capability `json:"image"`
	File    Capability `json:"file"`
	Voice   Capability `json:"voice"`
	Video   Capability `json:"video"`
	Quote   Capability `json:"quote"`
	Mention Capability `json:"mention"`
	// VoiceDelivery is "text" or "file". Empty is treated as "file".
	VoiceDelivery string `json:"voiceDelivery,omitempty"`
}

type SessionCapabilities struct {
	RecallOwn Capability `json:"recallOwn"`
}

// ManageCapabilities is the wire form of group moderation. Every operation is
// separate because platform support differs per operation, not as a whole.
type ManageCapabilities struct {
	Invite      Capability `json:"invite"`
	Remove      Capability `json:"remove"`
	Mute        Capability `json:"mute"`
	Unmute      Capability `json:"unmute"`
	MuteAll     Capability `json:"muteAll"`
	UnmuteAll   Capability `json:"unmuteAll"`
	Announce    Capability `json:"announce"`
	SetAdmin    Capability `json:"setAdmin"`
	RemoveAdmin Capability `json:"removeAdmin"`
	Rename      Capability `json:"rename"`
	Leave       Capability `json:"leave"`
	ListMembers Capability `json:"listMembers"`
}

// Limits are host-imposed quotas. Extensions must honour them: oversized
// batches are rejected rather than partially applied.
type Limits struct {
	MaxEventBytes          int64 `json:"maxEventBytes"`
	MaxEventBatch          int   `json:"maxEventBatch"`
	MaxOutstandingCommands int   `json:"maxOutstandingCommands"`
}

// RegisterResponse is returned by POST /v1/register.
type RegisterResponse struct {
	Protocol         string `json:"protocol"`
	SessionID        string `json:"sessionId"`
	Token            string `json:"token"`
	HeartbeatSeconds int    `json:"heartbeatSeconds"`
	Limits           Limits `json:"limits"`
	// Features lists optional capabilities the host accepts. A plugin must not
	// use manifest pages or pages.update unless FeaturePagesV1 is present.
	Features []string `json:"features,omitempty"`
}

// Manifest identifier rules. They are exported as strings because the plugin
// SDK generates its JSON Schema from them (`relaybot spec --json`); the host
// compiles the same text below, so the two cannot drift.
const (
	// PluginIDPattern is every manifest id: 2..64 characters, initial
	// lowercase letter or digit, then lowercase letters, digits, dot,
	// underscore or hyphen.
	PluginIDPattern = `^[a-z0-9][a-z0-9._-]{1,63}$`
	// ToolNamePattern is every tool name: 1..64 characters, same alphabet as
	// a plugin id.
	ToolNamePattern = `^[a-z0-9][a-z0-9._-]{0,63}$`
)

// ReservedTriggers are trigger tokens the host owns; a plugin may not declare
// them.
var ReservedTriggers = []string{"bot", "/bot"}

var (
	manifestID = regexp.MustCompile(PluginIDPattern)
	toolName   = regexp.MustCompile(ToolNamePattern)
	eventNames = map[string]bool{
		"message.created":  true,
		"message.recalled": true,
		"account.status":   true,
		"unknown":          true,
	}
	// pluginEvents is the v1 plugin event set. account.status is host-internal;
	// a plugin receives message.recalled only when it subscribes to it.
	pluginEvents = map[string]bool{
		"message.created":  true,
		"message.recalled": true,
	}
)

var loginMethods = map[string]bool{"qr": true, "password": true}

func validateLoginMethods(methods []string) error {
	seen := make(map[string]bool, len(methods))
	for _, method := range methods {
		value := strings.TrimSpace(method)
		if !loginMethods[value] {
			return fmt.Errorf("unknown login method %q", method)
		}
		if seen[value] {
			return fmt.Errorf("duplicate login method %q", value)
		}
		seen[value] = true
	}
	return nil
}

// validateServices accepts only pages a browser can open safely. Remote hosts
// must use https; plain http is allowed only for loopback, where the adapter
// actually runs. Credentials in the URL are rejected: the panel renders these
// links as-is.
func validateServices(services []ServiceDescriptor) error {
	seen := make(map[string]bool, len(services))
	for _, service := range services {
		id := strings.TrimSpace(service.ID)
		if !manifestID.MatchString(id) {
			return fmt.Errorf("protocol: invalid service id %q", service.ID)
		}
		if seen[id] {
			return fmt.Errorf("protocol: duplicate service id %q", id)
		}
		seen[id] = true
		if len([]rune(service.Title)) > 80 {
			return fmt.Errorf("protocol: service %q title is too long", id)
		}
		raw := strings.TrimSpace(service.URL)
		if raw == "" || len(raw) > 2048 {
			return fmt.Errorf("protocol: service %q has an invalid url", id)
		}
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Host == "" || parsed.User != nil {
			return fmt.Errorf("protocol: service %q has an invalid url", id)
		}
		switch parsed.Scheme {
		case "https":
		case "http":
			host := parsed.Hostname()
			if host != "localhost" {
				ip := net.ParseIP(host)
				if ip == nil || !ip.IsLoopback() {
					return fmt.Errorf("protocol: service %q must use https unless it points at loopback", id)
				}
			}
		default:
			return fmt.Errorf("protocol: service %q must use http or https", id)
		}
	}
	return nil
}

// Validate checks the fields the host relies on before accepting a session.
// Unknown fields are ignored by encoding/json; this only rejects ambiguous or
// unsafe manifests.
func (m Manifest) Validate() error {
	if m.Protocol != Version {
		return fmt.Errorf("protocol: unsupported protocol %q, want %q", m.Protocol, Version)
	}
	switch m.Kind {
	case KindAdapter, KindPlugin:
	default:
		return fmt.Errorf("protocol: unknown kind %q", m.Kind)
	}
	if !manifestID.MatchString(m.ID) {
		return fmt.Errorf("protocol: invalid extension id %q", m.ID)
	}
	if strings.TrimSpace(m.Version) == "" {
		return errors.New("protocol: extension version is required")
	}
	if m.Settings != nil && len(m.Settings.Schema) > 0 && !json.Valid(m.Settings.Schema) {
		return errors.New("protocol: settings schema is not valid JSON")
	}
	if err := validateServices(m.Services); err != nil {
		return err
	}
	if m.Kind == KindAdapter {
		if len(m.Pages) > 0 {
			return errors.New("protocol: adapters must not declare pages")
		}
	} else if err := ValidatePages(m.Pages); err != nil {
		return err
	}
	for _, event := range m.Events {
		if !eventNames[event] {
			return fmt.Errorf("protocol: unknown event type %q", event)
		}
	}
	if m.Kind == KindAdapter {
		if len(m.Channels) == 0 {
			return errors.New("protocol: adapter must declare at least one channel")
		}
		if m.Capabilities == nil {
			return errors.New("protocol: adapter must declare capabilities")
		}
		if err := m.Capabilities.Validate(); err != nil {
			return err
		}
		seen := make(map[string]bool, len(m.Channels))
		for _, ch := range m.Channels {
			if strings.TrimSpace(ch.ID) == "" {
				return errors.New("protocol: channel id is required")
			}
			if seen[ch.ID] {
				return fmt.Errorf("protocol: duplicate channel id %q", ch.ID)
			}
			seen[ch.ID] = true
			if ch.Login != nil {
				if err := validateLoginMethods(ch.Login.Methods); err != nil {
					return fmt.Errorf("protocol: channel %q: %w", ch.ID, err)
				}
			}
		}
	}
	if m.Kind == KindPlugin {
		if err := m.validatePlugin(); err != nil {
			return err
		}
	}
	return nil
}

func (m Manifest) validatePlugin() error {
	if len(m.Channels) > 0 {
		return errors.New("protocol: plugin must not declare channels")
	}
	if m.Access != nil {
		mode := strings.TrimSpace(m.Access.Mode)
		if mode != "" && mode != AccessWhitelist && mode != AccessBlacklist {
			return fmt.Errorf("protocol: unknown access mode %q", mode)
		}
		for _, scope := range []struct {
			name  string
			value string
		}{
			{"dataScope", m.Access.DataScope},
			{"sendScope", m.Access.SendScope},
		} {
			value := strings.TrimSpace(scope.value)
			if value != "" && value != ScopeScoped && value != ScopeAll {
				return fmt.Errorf("protocol: unknown %s %q", scope.name, value)
			}
		}
	}
	if m.Capabilities != nil {
		return errors.New("protocol: plugin must not declare channel capabilities")
	}
	for _, event := range m.Events {
		if !pluginEvents[event] {
			return fmt.Errorf("protocol: event type %q is not available to plugins in v1", event)
		}
	}
	trigger := strings.TrimSpace(m.Trigger)
	if trigger != "" {
		if strings.ContainsFunc(trigger, unicode.IsSpace) {
			return fmt.Errorf("protocol: trigger %q must be a single token", trigger)
		}
		for _, reserved := range ReservedTriggers {
			if trigger == reserved {
				return fmt.Errorf("protocol: trigger %q is reserved by the host", trigger)
			}
		}
	}
	seen := make(map[string]bool, len(m.Tools))
	for _, tool := range m.Tools {
		name := strings.TrimSpace(tool.Name)
		if !toolName.MatchString(name) {
			return fmt.Errorf("protocol: invalid tool name %q", tool.Name)
		}
		if seen[name] {
			return fmt.Errorf("protocol: duplicate tool name %q", name)
		}
		seen[name] = true
		if len(tool.InputSchema) > 0 && !json.Valid(tool.InputSchema) {
			return fmt.Errorf("protocol: tool %q has an invalid input schema", name)
		}
	}
	// Duplicates are tolerated: the host stores one row per (plugin, service).
	for _, permission := range m.Permissions {
		name := strings.TrimSpace(permission)
		if !HostServices[name] {
			return fmt.Errorf("protocol: unknown host service %q", permission)
		}
	}
	return nil
}

// Validate checks every capability and enforces the rule that a conditional
// capability must carry at least one constraint.
func (c Capabilities) Validate() error {
	checks := []struct {
		name string
		cap  Capability
	}{
		{"send.text", c.Send.Text},
		{"send.mention", c.Send.Mention},
		{"send.reply", c.Send.Reply},
		{"send.image", c.Send.Image},
		{"send.file", c.Send.File},
		{"send.voice", c.Send.Voice},
		{"send.video", c.Send.Video},
		{"send.passThrough", c.Send.PassThrough},
		{"receive.text", c.Receive.Text},
		{"receive.image", c.Receive.Image},
		{"receive.file", c.Receive.File},
		{"receive.voice", c.Receive.Voice},
		{"receive.video", c.Receive.Video},
		{"receive.quote", c.Receive.Quote},
		{"receive.mention", c.Receive.Mention},
		{"session.recallOwn", c.Session.RecallOwn},
		{"manage.invite", c.Manage.Invite},
		{"manage.remove", c.Manage.Remove},
		{"manage.mute", c.Manage.Mute},
		{"manage.unmute", c.Manage.Unmute},
		{"manage.muteAll", c.Manage.MuteAll},
		{"manage.unmuteAll", c.Manage.UnmuteAll},
		{"manage.announce", c.Manage.Announce},
		{"manage.setAdmin", c.Manage.SetAdmin},
		{"manage.removeAdmin", c.Manage.RemoveAdmin},
		{"manage.rename", c.Manage.Rename},
		{"manage.leave", c.Manage.Leave},
		{"manage.listMembers", c.Manage.ListMembers},
	}
	for _, check := range checks {
		if err := validateCapability(check.name, check.cap); err != nil {
			return err
		}
	}
	return nil
}

func validateCapability(name string, capability Capability) error {
	switch capability.Support {
	case "supported":
		return nil
	case "conditional":
		if capability.Constraints == nil || capability.Constraints.empty() {
			return fmt.Errorf("protocol: %s is conditional but has no constraints", name)
		}
		return nil
	// An omitted capability is simply not registered, which means unsupported.
	// Adapters therefore only spell out what they can do, not every gap.
	case "", "unsupported":
		if capability.Constraints != nil {
			return fmt.Errorf("protocol: %s is unsupported but has constraints", name)
		}
		return nil
	default:
		return fmt.Errorf("protocol: %s has unknown support level %q", name, capability.Support)
	}
}

func (c Constraints) empty() bool {
	return c.MaxBytes == 0 && c.MaxDuration == 0 && c.MaxSegments == 0 &&
		c.MaxTargets == 0 && len(c.ChatTypes) == 0 && len(c.MediaSources) == 0 &&
		len(c.Formats) == 0 && !c.RequiresPublicURL && c.RequiresPlatformRole == ""
}

// ChannelIDs returns the channel identifiers declared by the manifest.
func (m Manifest) ChannelIDs() []string {
	ids := make([]string, 0, len(m.Channels))
	for _, ch := range m.Channels {
		ids = append(ids, ch.ID)
	}
	return ids
}
