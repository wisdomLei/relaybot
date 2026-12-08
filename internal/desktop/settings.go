package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	hostconfig "github.com/wisdomLei/relaybot/internal/config"
)

// PortSettingsOptions configures the tray-driven port settings page.
type PortSettingsOptions struct {
	Root   string
	Config Config
	Layout Layout
	Logger *slog.Logger
	// OnSave persists the new listen value. The app schedules a restart after
	// the page responds.
	OnSave func(listen string) error
}

// PortSettings is a token-guarded loopback page that changes only the panel
// port (and the auto/fixed choice), preserving the data directory.
type PortSettings struct {
	opts      PortSettingsOptions
	token     string
	url       string
	listener  net.Listener
	server    *http.Server
	closeOnce sync.Once
	logger    *slog.Logger
}

// StartPortSettings starts the settings page immediately.
func StartPortSettings(opts PortSettingsOptions) (*PortSettings, error) {
	opts.Config = opts.Config.Normalize()
	if opts.Layout.Root == "" {
		opts.Layout = LayoutFor(opts.Root, opts.Config)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.OnSave == nil {
		return nil, errors.New("settings: OnSave is required")
	}
	token, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start settings listener: %w", err)
	}
	settings := &PortSettings{
		opts:     opts,
		token:    token,
		listener: listener,
		logger:   opts.Logger,
	}
	settings.url = fmt.Sprintf("http://%s/?token=%s",
		listener.Addr().String(), url.QueryEscape(token))
	settings.server = &http.Server{
		Handler:           http.HandlerFunc(settings.handle),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
	}
	go func() {
		err := settings.server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			settings.logger.Error("settings server stopped", "error", err)
		}
	}()
	return settings, nil
}

// URL is the tokenised loopback URL to open in the browser.
func (s *PortSettings) URL() string { return s.url }

// Close stops the settings server.
func (s *PortSettings) Close() {
	s.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.server.Shutdown(ctx)
		_ = s.listener.Close()
	})
}

func (s *PortSettings) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost {
		s.handleSubmit(w, r)
		return
	}
	if !tokenEqual(s.token, r.URL.Query().Get("token")) {
		http.Error(w, "invalid or missing settings token", http.StatusForbidden)
		return
	}
	port, auto := portFromListen(s.opts.Config.Listen)
	renderConfigPage(w, configPageData{
		Title:    "RelayBot 端口设置",
		Subtitle: "修改面板监听端口后，RelayBot 会自动重启。数据目录保持不变：" + s.opts.Layout.DataDir,
		Action:   "/",
		Token:    s.token,
		Port:     port,
		Auto:     auto,
		Hint:     "浏览器缓存了旧的面板地址时，请从托盘菜单重新打开面板。",
	})
}

func (s *PortSettings) handleSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !tokenEqual(s.token, r.FormValue("token")) {
		http.Error(w, "invalid or missing settings token", http.StatusForbidden)
		return
	}
	auto := strings.EqualFold(r.FormValue("mode"), "auto")
	listen := ListenAuto
	if !auto {
		parsed, err := parsePort(strings.TrimSpace(r.FormValue("port")))
		if err != nil {
			s.renderError(w, r, "端口必须是 1 到 65535 之间的整数")
			return
		}
		if err := hostconfig.ValidatePort(parsed); err != nil {
			s.renderError(w, r, "端口必须是 1 到 65535 之间的整数")
			return
		}
		listen, err = ListenFromPort(parsed)
		if err != nil {
			s.renderError(w, r, err.Error())
			return
		}
	}
	if err := s.opts.OnSave(listen); err != nil {
		s.renderError(w, r, err.Error())
		return
	}
	s.logger.Info("desktop settings changed listen address", "listen", listen)
	renderConfigPage(w, configPageData{
		Title:    "RelayBot 端口设置",
		Subtitle: "新的监听设置已保存。",
		Done:     true,
		Status:   fmt.Sprintf("端口设置已保存：%s。服务正在重启，稍后可从托盘菜单重新打开面板。", listen),
	})
}

func (s *PortSettings) renderError(w http.ResponseWriter, r *http.Request, message string) {
	auto := strings.EqualFold(r.FormValue("mode"), "auto")
	port := defaultListenPort
	if entered, err := parsePort(strings.TrimSpace(r.FormValue("port"))); err == nil && entered > 0 {
		port = entered
	}
	renderConfigPage(w, configPageData{
		Title:    "RelayBot 端口设置",
		Subtitle: "修改面板监听端口后，RelayBot 会自动重启。数据目录保持不变：" + s.opts.Layout.DataDir,
		Action:   "/",
		Token:    s.token,
		Port:     port,
		Auto:     auto,
		Error:    message,
		Hint:     "浏览器缓存了旧的面板地址时，请从托盘菜单重新打开面板。",
	})
}
