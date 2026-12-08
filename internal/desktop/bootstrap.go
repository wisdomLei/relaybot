package desktop

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	hostconfig "github.com/wisdomLei/relaybot/internal/config"
)

// BootstrapOptions configures the one-time first-run wizard.
type BootstrapOptions struct {
	Root string
	// ConfigPath is the relaybot.json the wizard writes. It defaults to
	// <Root>/relaybot.json; relative data-directory input is resolved against
	// the config file's directory.
	ConfigPath string
	Layout     Layout
	Config     Config
	Logger     *slog.Logger
}

type bootstrapReady struct {
	URL string
	Err error
}

// Bootstrap is a token-guarded loopback HTTP page that selects the data
// directory and listen port, writes relaybot.json atomically, then waits for
// the shell to report the host's panel URL so the browser can be redirected
// there.
type Bootstrap struct {
	opts      BootstrapOptions
	token     string
	url       string
	listener  net.Listener
	server    *http.Server
	submitted chan Config
	ready     chan bootstrapReady
	used      atomic.Bool
	submitMu  sync.Mutex
	closeOnce sync.Once
	closed    chan struct{}
	logger    *slog.Logger
}

// NewBootstrap starts the loopback wizard immediately.
func NewBootstrap(opts BootstrapOptions) (*Bootstrap, error) {
	opts.Config = opts.Config.Normalize()
	if opts.ConfigPath == "" {
		opts.ConfigPath = filepath.Join(opts.Root, ConfigFileName)
	}
	if opts.Layout.Root == "" {
		opts.Layout = LayoutFor(filepath.Dir(opts.ConfigPath), opts.Config)
		opts.Layout.Root = opts.Root
	}
	opts.Layout.ConfigPath = opts.ConfigPath
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	token, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start bootstrap listener: %w", err)
	}
	bootstrap := &Bootstrap{
		opts:      opts,
		token:     token,
		listener:  listener,
		submitted: make(chan Config, 1),
		ready:     make(chan bootstrapReady, 1),
		closed:    make(chan struct{}),
		logger:    opts.Logger,
	}
	bootstrap.url = fmt.Sprintf("http://%s/?token=%s",
		listener.Addr().String(), url.QueryEscape(token))
	bootstrap.server = &http.Server{
		Handler:           http.HandlerFunc(bootstrap.handle),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      3 * time.Minute,
	}
	go func() {
		err := bootstrap.server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			bootstrap.logger.Error("bootstrap server stopped", "error", err)
		}
		close(bootstrap.closed)
	}()
	return bootstrap, nil
}

// URL is the tokenised loopback URL to open in the browser.
func (b *Bootstrap) URL() string { return b.url }

// BaseURL is the loopback origin without the token. Safe to log.
func (b *Bootstrap) BaseURL() string {
	return "http://" + b.listener.Addr().String()
}

// Listen is the loopback address without the token. Safe to log.
func (b *Bootstrap) Listen() string { return b.listener.Addr().String() }

// WaitSubmitted blocks until the user submits a valid configuration.
func (b *Bootstrap) WaitSubmitted(ctx context.Context) (Config, error) {
	select {
	case config := <-b.submitted:
		return config, nil
	case <-ctx.Done():
		return Config{}, ctx.Err()
	}
}

// Ready unblocks the pending form submission and redirects the browser to
// target, or shows err when startup failed.
func (b *Bootstrap) Ready(target string, err error) {
	result := bootstrapReady{URL: target, Err: err}
	select {
	case b.ready <- result:
	default:
		// A result is already queued; first one wins.
	}
}

// Close stops the wizard. It waits for the active request (the redirect)
// briefly before closing the listener.
func (b *Bootstrap) Close() {
	b.closeOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = b.server.Shutdown(ctx)
		_ = b.listener.Close()
	})
}

func (b *Bootstrap) handle(w http.ResponseWriter, r *http.Request) {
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
		b.handleSubmit(w, r)
		return
	}
	if b.used.Load() {
		b.writeUsed(w)
		return
	}
	if !tokenEqual(b.token, r.URL.Query().Get("token")) {
		b.writeForbidden(w)
		return
	}
	port, auto := portFromListen(b.opts.Config.Listen)
	hint := "此页面只能提交一次；令牌只在本机回环地址上有效。"
	// The documented default is 8090, but another program may already own it.
	// Preselect automatic port selection instead of letting the first start fail;
	// the administrator can still type a different fixed port.
	if !auto && CheckListenAvailable(b.opts.Config.Listen) != nil {
		auto = true
		hint = fmt.Sprintf("端口 %d 已被占用，已预选自动端口；也可以填写其他空闲端口。", port)
	}
	renderConfigPage(w, configPageData{
		Title:       "RelayBot 初始化",
		Subtitle:    "首次运行：选择数据目录和面板端口。配置只写入本机的 relaybot.json。",
		Action:      "/",
		Token:       b.token,
		DataDir:     b.opts.Layout.DataDir,
		ShowDataDir: true,
		Port:        port,
		Auto:        auto,
		Hint:        hint,
	})
}

func (b *Bootstrap) handleSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	if !tokenEqual(b.token, r.FormValue("token")) {
		b.writeForbidden(w)
		return
	}
	if b.used.Load() {
		b.writeUsed(w)
		return
	}
	config, dataDir, err := b.formConfig(r)
	if err != nil {
		b.renderFormError(w, r, err)
		return
	}
	// Serialize submissions: two clicks in quick succession must not write two
	// different configurations or consume the page twice.
	b.submitMu.Lock()
	defer b.submitMu.Unlock()
	if b.used.Load() {
		b.writeUsed(w)
		return
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		b.renderFormError(w, r, fmt.Errorf("无法创建数据目录: %w", err))
		return
	}
	layout := LayoutFor(b.configDir(), config)
	layout.ConfigPath = b.opts.ConfigPath
	if err := os.MkdirAll(layout.LogDir, 0o700); err != nil {
		b.renderFormError(w, r, fmt.Errorf("无法创建日志目录: %w", err))
		return
	}
	if err := SaveConfigFile(b.opts.ConfigPath, config); err != nil {
		b.renderFormError(w, r, fmt.Errorf("无法写入 relaybot.json: %w", err))
		return
	}
	b.used.Store(true)
	b.logger.Info("desktop bootstrap saved configuration",
		"data_dir", config.DataDir, "listen", config.Listen)
	select {
	case b.submitted <- config:
	default:
	}
	select {
	case result := <-b.ready:
		if result.Err != nil {
			b.renderStartFailure(w, result.Err)
			return
		}
		http.Redirect(w, r, result.URL, http.StatusSeeOther)
	case <-time.After(2 * time.Minute):
		b.renderStartFailure(w, errors.New("服务启动超时，请查看日志后重试"))
	case <-r.Context().Done():
	}
}

// configDir is the directory relaybot.json lives in. Relative data_dir input
// is resolved against it, matching the host.
func (b *Bootstrap) configDir() string {
	return filepath.Dir(b.opts.ConfigPath)
}

func (b *Bootstrap) formConfig(r *http.Request) (Config, string, error) {
	auto := strings.EqualFold(r.FormValue("mode"), "auto")
	listen := ListenAuto
	if !auto {
		parsed, err := parsePort(strings.TrimSpace(r.FormValue("port")))
		if err != nil {
			return Config{}, "", errors.New("端口必须是 1 到 65535 之间的整数")
		}
		if err := hostconfig.ValidatePort(parsed); err != nil {
			return Config{}, "", errors.New("端口必须是 1 到 65535 之间的整数")
		}
		listen, err = ListenFromPort(parsed)
		if err != nil {
			return Config{}, "", err
		}
	}
	dataDirInput := strings.TrimSpace(r.FormValue("data_dir"))
	if dataDirInput == "" {
		return Config{}, "", errors.New("数据目录不能为空")
	}
	dataDir := ResolvePath(b.configDir(), dataDirInput)
	if info, err := os.Stat(dataDir); err == nil && !info.IsDir() {
		return Config{}, "", fmt.Errorf("数据目录 %s 是一个文件", dataDir)
	}
	config := b.opts.Config
	config.DataDir = StorePath(b.configDir(), dataDir)
	config.Listen = listen
	if strings.TrimSpace(config.LogDir) == "" {
		config.LogDir = DefaultLogDir
	}
	if err := ValidateListen(config.Listen); err != nil {
		return Config{}, "", err
	}
	return config, dataDir, nil
}

func (b *Bootstrap) renderFormError(w http.ResponseWriter, r *http.Request, err error) {
	dataDir := strings.TrimSpace(r.FormValue("data_dir"))
	if dataDir == "" {
		dataDir = b.opts.Layout.DataDir
	}
	auto := strings.EqualFold(r.FormValue("mode"), "auto")
	port := defaultListenPort
	if entered, parseErr := parsePort(strings.TrimSpace(r.FormValue("port"))); parseErr == nil && entered > 0 {
		port = entered
	}
	renderConfigPage(w, configPageData{
		Title:       "RelayBot 初始化",
		Subtitle:    "首次运行：选择数据目录和面板端口。配置只写入本机的 relaybot.json。",
		Action:      "/",
		Token:       b.token,
		DataDir:     dataDir,
		ShowDataDir: true,
		Port:        port,
		Auto:        auto,
		Error:       err.Error(),
		Hint:        "此页面只能提交一次；令牌只在本机回环地址上有效。",
	})
}

func (b *Bootstrap) renderStartFailure(w http.ResponseWriter, err error) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>RelayBot 启动失败</title>
<style>body{font:15px/1.6 "Segoe UI",system-ui,sans-serif;margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;background:#f4f6f9;color:#18222d}
.card{max-width:560px;background:#fff;border:1px solid #d8dee7;border-radius:14px;padding:28px}
h1{font-size:20px;margin:0 0 10px}p{color:#5f6b78}code{background:#f1f3f6;padding:2px 6px;border-radius:5px}</style></head>
<body><main class="card"><h1>RelayBot 启动失败</h1><p>%s</p>
<p>配置已保存。修复问题后可从托盘菜单重启，或查看 <code>logs</code> 目录中的日志。</p></main></body></html>`,
		htmlEscape(err.Error()))
}

func (b *Bootstrap) writeForbidden(w http.ResponseWriter) {
	http.Error(w, "invalid or missing bootstrap token", http.StatusForbidden)
}

func (b *Bootstrap) writeUsed(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusGone)
	_, _ = w.Write([]byte("this bootstrap page has already been used\n"))
}

func tokenEqual(expected, actual string) bool {
	if expected == "" || actual == "" {
		return false
	}
	if len(expected) != len(actual) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(actual)) == 1
}

func htmlEscape(value string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		`"`, "&quot;",
		"'", "&#39;",
	)
	return replacer.Replace(value)
}
