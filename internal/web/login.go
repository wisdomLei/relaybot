package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/store"
)

// LoginResult is the host-side answer to one login command. It mirrors what the
// adapter returned; the panel only displays it and never persists it.
type LoginResult struct {
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	QRDataURL string    `json:"qrDataUrl,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
}

// LoginCommands forwards panel input to the adapter that owns a channel. The
// host holds no platform session: it renders the form, forwards the input and
// displays whatever the adapter answers.
type LoginCommands struct {
	// Start begins a QR login. refresh asks for the state of a running flow
	// instead of a new one.
	Start func(ctx context.Context, channelID string, refresh bool) (LoginResult, error)
	// Submit forwards credentials. The password is never stored or logged.
	Submit func(ctx context.Context, channelID, username, password string) (LoginResult, error)
	// Cancel abandons the running flow.
	Cancel func(ctx context.Context, channelID string) (LoginResult, error)
}

// loginFlow is one channel's in-memory login state. Nothing here is written to
// the database: a host restart loses it, which is fine because the adapter
// owns the real login session.
type loginFlow struct {
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	QRDataURL string    `json:"qrDataUrl,omitempty"`
	ExpiresAt time.Time `json:"expiresAt,omitempty"`
	UpdatedAt time.Time `json:"updatedAt"`
	// refreshedAt rate-limits the automatic status refresh so a poll loop
	// cannot turn into a command flood on the adapter.
	refreshedAt time.Time
}

const (
	loginFlowTTL          = 15 * time.Minute
	loginRefreshInterval  = 3 * time.Second
	loginPollTimeout      = 5 * time.Second
	loginMaxUsernameRunes = 128
	loginMaxPasswordRunes = 512
)

// LoginView is the render-time form of one channel's login flow.
type LoginView struct {
	Status     string
	Label      string
	Reason     string
	QRDataURL  string
	ExpiresAt  time.Time
	UpdatedAt  time.Time
	HasQR      bool
	CanRefresh bool
}

// SetLoginCommands injects the adapter-facing login entry points.
func (s *Server) SetLoginCommands(commands LoginCommands) {
	if s == nil {
		return
	}
	s.login = commands
	s.loginFlows = make(map[string]*loginFlow)
}

// loginFlowsFor returns the current in-memory flows for the panel. Expired
// entries are dropped, so a stale QR code never reaches the page.
func (s *Server) loginFlowsFor() map[string]LoginView {
	views := make(map[string]LoginView)
	if s == nil {
		return views
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	now := time.Now()
	for id, flow := range s.loginFlows {
		if now.Sub(flow.UpdatedAt) > loginFlowTTL {
			delete(s.loginFlows, id)
			continue
		}
		views[id] = flow.view(now)
	}
	return views
}

func (f *loginFlow) view(now time.Time) LoginView {
	status := f.Status
	qr := f.QRDataURL
	expires := f.ExpiresAt
	if !expires.IsZero() && now.After(expires) && (status == "waiting" || status == "scanned") {
		status = "expired"
		qr = ""
	}
	return LoginView{
		Status:     status,
		Label:      loginStatusLabel(status),
		Reason:     f.Reason,
		QRDataURL:  qr,
		ExpiresAt:  expires,
		UpdatedAt:  f.UpdatedAt,
		HasQR:      qr != "",
		CanRefresh: status == "waiting" || status == "scanned" || status == "expired",
	}
}

// rememberLogin stores one adapter answer for a channel.
func (s *Server) rememberLogin(channelID string, result LoginResult) {
	if s == nil {
		return
	}
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	if s.loginFlows == nil {
		s.loginFlows = make(map[string]*loginFlow)
	}
	status := strings.TrimSpace(result.Status)
	if status == "" {
		status = "waiting"
	}
	flow := &loginFlow{
		Status:    status,
		Reason:    result.Reason,
		QRDataURL: result.QRDataURL,
		ExpiresAt: result.ExpiresAt,
		UpdatedAt: time.Now(),
	}
	// A status-only answer keeps the QR code that is still on screen; the
	// adapter tells us when the code is replaced or gone.
	if flow.QRDataURL == "" {
		if previous, ok := s.loginFlows[channelID]; ok && previous.QRDataURL != "" &&
			(previous.ExpiresAt.IsZero() || time.Now().Before(previous.ExpiresAt)) &&
			(status == "waiting" || status == "scanned") {
			flow.QRDataURL = previous.QRDataURL
			flow.ExpiresAt = previous.ExpiresAt
		}
	}
	s.loginFlows[channelID] = flow
}

func (s *Server) forgetLogin(channelID string) {
	if s == nil {
		return
	}
	s.loginMu.Lock()
	delete(s.loginFlows, channelID)
	s.loginMu.Unlock()
}

// channelLoginMethods returns the login methods the adapter reported for a
// registered channel. An empty slice means the channel offers no login entry.
func (s *Server) channelLoginMethods(channelID string) []string {
	if s == nil || channelID == "" {
		return nil
	}
	for _, process := range s.adapterViews() {
		for _, view := range process.Channels {
			if view.ID == channelID {
				return view.LoginModes
			}
		}
	}
	return nil
}

func (s *Server) offersLoginMethod(channelID, method string) bool {
	for _, declared := range s.channelLoginMethods(channelID) {
		if strings.TrimSpace(declared) == method {
			return true
		}
	}
	return false
}

func (s *Server) loginReady(channelID, method string) (string, bool) {
	if !s.channelRegistered(channelID) {
		return "渠道不存在或未注册", false
	}
	if s.login.Start == nil && s.login.Submit == nil && s.login.Cancel == nil {
		return "宿主未接入登录转发", false
	}
	if method != "" && !s.offersLoginMethod(channelID, method) {
		return "该渠道未上报这种登录方式", false
	}
	return "", true
}

// handleLoginStart asks the adapter for a QR code. refresh=1 keeps the running
// flow and only asks for its current state.
func (s *Server) handleLoginStart(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	channelID := r.PathValue("channelId")
	if problem, ok := s.loginReady(channelID, "qr"); !ok {
		s.redirect(w, r, "", problem)
		return
	}
	refresh := r.FormValue("refresh") != ""
	_ = s.store.AddAudit(r.Context(), session.Actor, "channel.login.start", channelID, "qr")
	ctx, cancel := context.WithTimeout(r.Context(), loginPollTimeout*4)
	defer cancel()
	result, err := s.login.Start(ctx, channelID, refresh)
	if err != nil {
		s.logger.Warn("login start failed", "channel", channelID, "error", err)
		s.auditLoginResult(r.Context(), session, channelID, "failed")
		s.redirect(w, r, "", "适配器未返回二维码："+s.publicError(err))
		return
	}
	s.rememberLogin(channelID, result)
	s.auditLoginResult(r.Context(), session, channelID, result.Status)
	s.redirect(w, r, "已向适配器请求登录二维码", "")
}

// handleChannelLoginSubmit forwards credentials. The password exists only in
// this request and in the command frame sent to the adapter.
func (s *Server) handleChannelLoginSubmit(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	channelID := r.PathValue("channelId")
	if problem, ok := s.loginReady(channelID, "password"); !ok {
		s.redirect(w, r, "", problem)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	if username == "" || len([]rune(username)) > loginMaxUsernameRunes {
		s.redirect(w, r, "", "请填写账号")
		return
	}
	if password == "" || len([]rune(password)) > loginMaxPasswordRunes {
		s.redirect(w, r, "", "请填写密码")
		return
	}
	// The audit detail carries the channel id only: no username, no password.
	_ = s.store.AddAudit(r.Context(), session.Actor, "channel.login.submit", channelID, channelID)
	ctx, cancel := context.WithTimeout(r.Context(), loginPollTimeout*4)
	defer cancel()
	result, err := s.login.Submit(ctx, channelID, username, password)
	// Drop the credential as early as possible; the form value stays in the
	// parsed request only until this handler returns.
	password = ""
	if err != nil {
		// Never echo the error verbatim with the form: only the channel id and
		// the adapter's failure category are logged.
		s.logger.Warn("login submit failed", "channel", channelID, "username", username, "error", err)
		s.auditLoginResult(r.Context(), session, channelID, "failed")
		s.redirect(w, r, "", "适配器拒绝了登录请求："+s.publicError(err))
		return
	}
	s.rememberLogin(channelID, result)
	s.auditLoginResult(r.Context(), session, channelID, result.Status)
	s.redirect(w, r, "已把凭据转发给适配器", "")
}

// handleLoginCancel abandons the running flow and drops the QR code from memory.
func (s *Server) handleLoginCancel(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	channelID := r.PathValue("channelId")
	if problem, ok := s.loginReady(channelID, ""); !ok {
		s.redirect(w, r, "", problem)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginPollTimeout*4)
	defer cancel()
	result, err := s.login.Cancel(ctx, channelID)
	s.forgetLogin(channelID)
	if err != nil {
		s.logger.Warn("login cancel failed", "channel", channelID, "error", err)
		s.redirect(w, r, "", "取消登录失败："+s.publicError(err))
		return
	}
	s.rememberLogin(channelID, LoginResult{Status: result.Status, Reason: result.Reason})
	s.auditLoginResult(r.Context(), session, channelID, result.Status)
	s.redirect(w, r, "已取消登录", "")
}

// handleLoginState answers the panel poll. A QR flow that is still running is
// refreshed against the adapter at most once per loginRefreshInterval; every
// other flow is served from memory.
func (s *Server) handleLoginState(w http.ResponseWriter, r *http.Request, _ store.AdminSession) {
	channelID := r.PathValue("channelId")
	if !s.channelRegistered(channelID) {
		http.Error(w, "unknown channel", http.StatusNotFound)
		return
	}
	s.refreshLoginFlow(r.Context(), channelID)
	view := s.loginFlowsFor()[channelID]
	label := view.Label
	if label == "" {
		label = loginStatusLabel(view.Status)
	}
	payload := map[string]any{
		"channelId": channelID,
		"status":    view.Status,
		"label":     label,
		"reason":    view.Reason,
		"qrDataUrl": view.QRDataURL,
		"expiresAt": view.ExpiresAt,
		"updatedAt": view.UpdatedAt,
		"serverNow": time.Now(),
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(payload)
}

// refreshLoginFlow asks the adapter for the current state of a running QR flow,
// rate-limited so the browser poll cannot flood the command stream.
func (s *Server) refreshLoginFlow(ctx context.Context, channelID string) {
	if s.login.Start == nil || !s.offersLoginMethod(channelID, "qr") {
		return
	}
	s.loginMu.Lock()
	flow := s.loginFlows[channelID]
	now := time.Now()
	if flow == nil || flow.Status != "waiting" && flow.Status != "scanned" ||
		now.Sub(flow.refreshedAt) < loginRefreshInterval {
		s.loginMu.Unlock()
		return
	}
	if !flow.ExpiresAt.IsZero() && now.After(flow.ExpiresAt) {
		s.loginMu.Unlock()
		return
	}
	flow.refreshedAt = now
	s.loginMu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, loginPollTimeout)
	defer cancel()
	result, err := s.login.Start(callCtx, channelID, true)
	if err != nil {
		// The adapter may not implement refresh; keep what we have and let the
		// next poll try again after the interval.
		s.logger.Debug("login refresh failed", "channel", channelID, "error", err)
		return
	}
	s.rememberLogin(channelID, result)
}

func (s *Server) auditLoginResult(ctx context.Context, session store.AdminSession, channelID, status string) {
	status = strings.TrimSpace(status)
	if status == "" {
		status = "unknown"
	}
	_ = s.store.AddAudit(ctx, session.Actor, "channel.login.result", channelID, status)
}

func loginStatusLabel(status string) string {
	switch status {
	case "waiting":
		return "等待扫码"
	case "scanned":
		return "已扫码，等待确认"
	case "success":
		return "登录成功"
	case "failed":
		return "登录失败"
	case "expired":
		return "二维码已过期"
	default:
		return "未开始"
	}
}
