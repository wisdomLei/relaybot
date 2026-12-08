package web

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/security"
	"github.com/wisdomLei/relaybot/internal/store"
)

func (s *Server) ensureSetupToken() error {
	ctx := context.Background()
	_, found, err := s.store.GetAdmin(ctx)
	if err != nil || found {
		return err
	}
	if _, err := os.Stat(s.cfg.SetupTokenPath); err == nil {
		return nil
	}
	token, err := security.RandomToken(24)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.cfg.SetupTokenPath, []byte(token+"\n"), 0o600); err != nil {
		return err
	}
	_ = security.ProtectFile(s.cfg.SetupTokenPath)
	s.logger.Info("first-run setup token created", "path", s.cfg.SetupTokenPath)
	return nil
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		// Chromium serializes the Origin header as "null" for form POSTs when
		// the document's referrer policy is no-referrer, which breaks the CSRF
		// origin check. same-origin keeps the Origin header intact.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

type authedHandler func(http.ResponseWriter, *http.Request, store.AdminSession)

func (s *Server) auth(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.session(r)
		if !ok {
			if r.Method == http.MethodPost {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			if !sameOrigin(r) {
				http.Error(w, "origin rejected", http.StatusForbidden)
				return
			}
			installPath := strings.HasPrefix(r.URL.Path, "/plugins/install") ||
				strings.HasPrefix(r.URL.Path, "/adapters/install")
			if installPath &&
				strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				// Package uploads are far larger than a form. ParseMultipartForm
				// keeps small parts in memory and large ones in temp files.
				r.Body = http.MaxBytesReader(w, r.Body, 256<<20)
				if err := r.ParseMultipartForm(8 << 20); err != nil {
					http.Error(w, "invalid multipart form", http.StatusBadRequest)
					return
				}
			} else {
				r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
				if err := r.ParseForm(); err != nil {
					http.Error(w, "invalid form", http.StatusBadRequest)
					return
				}
			}
			// JSON endpoints send the token in a header so the body stays one
			// JSON document; HTML forms keep the hidden field. Both are checked
			// against the same per-session value.
			csrf := r.FormValue("csrf")
			if csrf == "" {
				csrf = r.Header.Get("X-CSRF-Token")
			}
			if !security.EqualToken(csrf, session.CSRF) {
				http.Error(w, "csrf token mismatch", http.StatusForbidden)
				return
			}
		}
		next(w, r, session)
	}
}

func (s *Server) session(r *http.Request) (store.AdminSession, bool) {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return store.AdminSession{}, false
	}
	session, ok, err := s.store.GetAdminSession(r.Context(), security.HashToken(cookie.Value))
	if err != nil || !ok {
		return store.AdminSession{}, false
	}
	return session, true
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request, actor string) (store.AdminSession, error) {
	token, err := security.RandomToken(32)
	if err != nil {
		return store.AdminSession{}, err
	}
	csrf, err := security.RandomToken(24)
	if err != nil {
		return store.AdminSession{}, err
	}
	session := store.AdminSession{
		TokenHash: security.HashToken(token), CSRF: csrf, Actor: actor,
		ExpiresAt: time.Now().Add(sessionTTL),
	}
	if err := s.store.CreateAdminSession(r.Context(), session); err != nil {
		return store.AdminSession{}, err
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		Secure: s.secureCookie(r), SameSite: http.SameSiteStrictMode,
		MaxAge: int(sessionTTL / time.Second),
	})
	return session, nil
}

func (s *Server) secureCookie(r *http.Request) bool {
	return r.TLS != nil || strings.HasPrefix(strings.ToLower(s.cfg.PublicBaseURL), "https://")
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	_, found, err := s.store.GetAdmin(r.Context())
	if err != nil {
		http.Error(w, s.publicError(err), http.StatusInternalServerError)
		return
	}
	if found {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Prefill the setup token so the browser does not need to read the file
	// from disk. A missing or unreadable file simply leaves the field empty;
	// the value is never logged.
	setupToken := ""
	if content, err := os.ReadFile(s.cfg.SetupTokenPath); err == nil {
		setupToken = strings.TrimSpace(string(content))
	}
	s.render(w, "setup.html", pageData{
		Title: "初始化", Error: r.URL.Query().Get("err"),
		Message: r.URL.Query().Get("msg"), SetupToken: setupToken,
	})
}

func (s *Server) handleSetupSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if !sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !s.allowAttempt(r) {
		http.Redirect(w, r, "/setup?err="+url.QueryEscape("尝试过于频繁，请稍后再试"), http.StatusSeeOther)
		return
	}
	if _, found, _ := s.store.GetAdmin(r.Context()); found {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	token, err := os.ReadFile(s.cfg.SetupTokenPath)
	if err != nil {
		http.Redirect(w, r, "/setup?err="+url.QueryEscape("初始化令牌文件不存在，请重启服务"), http.StatusSeeOther)
		return
	}
	if !security.EqualToken(strings.TrimSpace(string(token)), strings.TrimSpace(r.FormValue("token"))) {
		s.noteFailure(r)
		http.Redirect(w, r, "/setup?err="+url.QueryEscape("初始化令牌不正确"), http.StatusSeeOther)
		return
	}
	password := r.FormValue("password")
	if password != r.FormValue("confirm") {
		http.Redirect(w, r, "/setup?err="+url.QueryEscape("两次输入的密码不一致"), http.StatusSeeOther)
		return
	}
	hash, err := security.HashPassword(password)
	if err != nil {
		http.Redirect(w, r, "/setup?err="+url.QueryEscape("密码至少需要 10 个字符"), http.StatusSeeOther)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	if username == "" {
		username = "admin"
	}
	if err := s.store.SetAdmin(r.Context(), username, hash); err != nil {
		http.Redirect(w, r, "/setup?err="+url.QueryEscape("保存管理员失败"), http.StatusSeeOther)
		return
	}
	_ = os.Remove(s.cfg.SetupTokenPath)
	_ = s.store.AddAudit(r.Context(), username, "admin.create", username, "")
	if _, err := s.createSession(w, r, username); err != nil {
		s.logger.Warn("create admin session", "error", err)
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	_, found, err := s.store.GetAdmin(r.Context())
	if err != nil {
		http.Error(w, s.publicError(err), http.StatusInternalServerError)
		return
	}
	if !found {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	s.render(w, "login.html", pageData{
		Title: "登录", Error: r.URL.Query().Get("err"),
	})
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	if !sameOrigin(r) {
		http.Error(w, "origin rejected", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !s.allowAttempt(r) {
		http.Redirect(w, r, "/login?err="+url.QueryEscape("尝试过于频繁，请稍后再试"), http.StatusSeeOther)
		return
	}
	admin, found, err := s.store.GetAdmin(r.Context())
	if err != nil || !found {
		http.Redirect(w, r, "/login?err="+url.QueryEscape("登录失败"), http.StatusSeeOther)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	if username != "" && !strings.EqualFold(username, admin.Username) {
		s.noteFailure(r)
		http.Redirect(w, r, "/login?err="+url.QueryEscape("用户名或密码错误"), http.StatusSeeOther)
		return
	}
	if !security.CheckPassword(admin.PasswordHash, r.FormValue("password")) {
		s.noteFailure(r)
		http.Redirect(w, r, "/login?err="+url.QueryEscape("用户名或密码错误"), http.StatusSeeOther)
		return
	}
	if _, err := s.createSession(w, r, admin.Username); err != nil {
		s.logger.Warn("create admin session", "error", err)
	}
	_ = s.store.AddAudit(r.Context(), admin.Username, "admin.login", admin.Username, "")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		_ = s.store.DeleteAdminSession(r.Context(), security.HashToken(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", HttpOnly: true,
		Secure: s.secureCookie(r), SameSite: http.SameSiteStrictMode, MaxAge: -1,
	})
	_ = session
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) allowAttempt(r *http.Request) bool {
	key := remoteIP(r)
	s.limitMu.Lock()
	defer s.limitMu.Unlock()
	now := time.Now()
	kept := s.limits[key][:0]
	for _, at := range s.limits[key] {
		if now.Sub(at) <= loginWindow {
			kept = append(kept, at)
		}
	}
	s.limits[key] = kept
	return len(kept) < maxAttempts
}

func (s *Server) noteFailure(r *http.Request) {
	key := remoteIP(r)
	s.limitMu.Lock()
	defer s.limitMu.Unlock()
	s.limits[key] = append(s.limits[key], time.Now())
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	// Browsers may null the Origin for same-origin form posts (for example
	// under a no-referrer policy or a sandboxed context). Sec-Fetch-Site is
	// set by the browser and cannot be forged by cross-site script, so it is
	// a safe fallback for that specific case.
	if strings.EqualFold(origin, "null") {
		return strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "same-origin")
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host)
}
