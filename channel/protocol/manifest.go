// Package protocol defines the versioned wire format between the RelayBot host
// and extension processes (channel adapters and plugins).
//
// The host never dials an extension. An extension connects out to the host,
// registers a manifest, and then exchanges JSON frames over HTTP and SSE. This
// keeps extensions usable behind NAT and makes local subprocesses, developer
// machines and remote machines follow the same path.
package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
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
}

// ChannelDescriptor is one channel instance an adapter can serve. A single
// adapter process may register several (for example two accounts).
type ChannelDescriptor struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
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
}

var (
	manifestID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)
	eventNames = map[string]bool{
		"message.created":  true,
		"message.recalled": true,
		"account.status":   true,
		"unknown":          true,
	}
)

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
