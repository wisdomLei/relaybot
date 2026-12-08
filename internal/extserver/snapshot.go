package extserver

import (
	"sort"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// ChannelInfo is the read-only view of one channel an adapter registered. It
// intentionally omits tokens, command queues and every mutable session field;
// the admin panel only needs identity and display data.
type ChannelInfo struct {
	ID           string
	Name         string
	AccountID    string
	AccountName  string
	LoginMethods []string
}

// SessionInfo is the read-only view of one extension session. One adapter
// process maps to one SessionInfo and therefore one process card in the panel;
// Channels maps to the channel blocks inside that card.
type SessionInfo struct {
	ExtensionID string
	Kind        protocol.Kind
	DisplayName string
	Version     string
	Remote      string
	Since       time.Time
	Channels    []ChannelInfo
	Services    []protocol.ServiceDescriptor
}

// Sessions returns a stable snapshot of every live extension session. Tokens
// and command streams are never exposed.
func (s *Server) Sessions() []SessionInfo {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	sessions := make([]*Session, 0, len(s.sessions))
	for _, session := range s.sessions {
		sessions = append(sessions, session)
	}
	s.mu.Unlock()

	result := make([]SessionInfo, 0, len(sessions))
	for _, session := range sessions {
		manifest := session.manifest
		info := SessionInfo{
			ExtensionID: session.adapterID,
			Kind:        manifest.Kind,
			DisplayName: manifest.DisplayName,
			Version:     manifest.Version,
			Remote:      session.remote,
			Since:       session.registeredAt,
			Services:    append([]protocol.ServiceDescriptor(nil), manifest.Services...),
		}
		for _, descriptor := range manifest.Channels {
			channel := ChannelInfo{
				ID:          descriptor.ID,
				Name:        descriptor.Name,
				AccountID:   descriptor.Account.ID,
				AccountName: descriptor.Account.Name,
			}
			if descriptor.Login != nil {
				channel.LoginMethods = append([]string(nil), descriptor.Login.Methods...)
			}
			info.Channels = append(info.Channels, channel)
		}
		sort.Slice(info.Channels, func(i, j int) bool {
			return info.Channels[i].ID < info.Channels[j].ID
		})
		result = append(result, info)
	}
	sort.Slice(result, func(i, j int) bool {
		return result[i].ExtensionID < result[j].ExtensionID
	})
	return result
}
