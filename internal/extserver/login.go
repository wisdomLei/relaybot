package extserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// LoginCommandTimeout bounds one login command round trip. A QR login answer
// is normally immediate; a password login may take a few seconds.
const LoginCommandTimeout = 20 * time.Second

// LoginResult is the host-side view of one login command answer. A QR answer
// carries the image data URL and its expiry; every other answer only carries a
// state and an optional reason.
type LoginResult struct {
	ChannelID string    `json:"channelId"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	QRDataURL string    `json:"qrDataUrl,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
}

// StartLogin asks the adapter that owns channelID to begin a QR login. With
// refresh set the host only asks for the state of a flow that is already
// running; the adapter must not start a new one.
func (s *Server) StartLogin(ctx context.Context, channelID string, refresh bool) (LoginResult, error) {
	session, err := s.loginSession(channelID, protocol.LoginMethodQR)
	if err != nil {
		return LoginResult{}, err
	}
	frame, err := protocol.NewLoginStartFrame(randomID("login_", 12), channelID, refresh)
	if err != nil {
		return LoginResult{}, err
	}
	s.logger.Info("login start", "channel", channelID, "session", session.id, "refresh", refresh)
	return session.login(ctx, frame, channelID)
}

// SubmitLogin forwards credentials to the adapter. The password is never
// logged, audited or stored; only the channel id and the username are
// recorded.
func (s *Server) SubmitLogin(ctx context.Context, channelID, username, password string) (LoginResult, error) {
	session, err := s.loginSession(channelID, protocol.LoginMethodPassword)
	if err != nil {
		return LoginResult{}, err
	}
	frame, err := protocol.NewLoginSubmitFrame(randomID("login_", 12), channelID, username, password)
	if err != nil {
		return LoginResult{}, err
	}
	// Deliberately no frame or payload in the log line: the payload carries the
	// password in clear text.
	s.logger.Info("login submit", "channel", channelID, "session", session.id, "username", username)
	return session.login(ctx, frame, channelID)
}

// CancelLogin asks the adapter to abandon the running login flow.
func (s *Server) CancelLogin(ctx context.Context, channelID string) (LoginResult, error) {
	session, err := s.loginSession(channelID, "")
	if err != nil {
		return LoginResult{}, err
	}
	frame, err := protocol.NewLoginCancelFrame(randomID("login_", 12), channelID)
	if err != nil {
		return LoginResult{}, err
	}
	s.logger.Info("login cancel", "channel", channelID, "session", session.id)
	return session.login(ctx, frame, channelID)
}

// loginSession finds the adapter session that registered channelID and checks
// that it declared the login method. An empty method skips the check, which is
// what cancel needs.
func (s *Server) loginSession(channelID, method string) (*Session, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: extension server is not running", channel.ErrUnavailable)
	}
	id := channel.ChannelID(strings.TrimSpace(channelID))
	if id == "" {
		return nil, fmt.Errorf("%w: login needs a channel id", channel.ErrNotFound)
	}
	s.mu.Lock()
	var found *Session
	for _, session := range s.sessions {
		if _, ok := session.senders[id]; ok {
			found = session
			break
		}
	}
	s.mu.Unlock()
	if found == nil {
		return nil, fmt.Errorf("%w: channel %q is not registered", channel.ErrNotFound, channelID)
	}
	if method != "" && !found.declaresLoginMethod(id, method) {
		return nil, fmt.Errorf("%w: channel %q does not offer %s login",
			channel.ErrUnsupported, channelID, method)
	}
	return found, nil
}

func (s *Session) declaresLoginMethod(id channel.ChannelID, method string) bool {
	for _, descriptor := range s.manifest.Channels {
		if channel.ChannelID(descriptor.ID) != id || descriptor.Login == nil {
			continue
		}
		for _, declared := range descriptor.Login.Methods {
			if strings.TrimSpace(declared) == method {
				return true
			}
		}
	}
	return false
}

// login sends one login command and normalises the adapter's answer. The
// channel id in the answer must match the command, so an adapter cannot answer
// for a different channel.
func (s *Session) login(ctx context.Context, frame protocol.Frame, channelID string) (LoginResult, error) {
	ctx, cancel := context.WithTimeout(ctx, LoginCommandTimeout)
	defer cancel()
	result, err := s.call(ctx, frame)
	if err != nil {
		return LoginResult{}, err
	}
	answer, err := result.DecodeLoginAnswer()
	if err != nil {
		return LoginResult{}, err
	}
	switch {
	case answer.QR != nil:
		qr := answer.QR
		if strings.TrimSpace(qr.ChannelID) != channelID {
			return LoginResult{}, fmt.Errorf("%w: login.qr answered for channel %q, want %q",
				channel.ErrUnsupported, qr.ChannelID, channelID)
		}
		status := strings.TrimSpace(qr.Status)
		if status == "" {
			status = protocol.LoginWaiting
		}
		return LoginResult{
			ChannelID: channelID, Status: status, Reason: qr.Reason,
			QRDataURL: qr.DataURL, ExpiresAt: qr.ExpiresAt,
		}, nil
	case answer.Status != nil:
		status := answer.Status
		if strings.TrimSpace(status.ChannelID) != channelID {
			return LoginResult{}, fmt.Errorf("%w: login.status answered for channel %q, want %q",
				channel.ErrUnsupported, status.ChannelID, channelID)
		}
		return LoginResult{
			ChannelID: channelID, Status: strings.TrimSpace(status.Status), Reason: status.Reason,
		}, nil
	default:
		return LoginResult{}, fmt.Errorf("%w: login answer carried no payload", channel.ErrUnsupported)
	}
}
