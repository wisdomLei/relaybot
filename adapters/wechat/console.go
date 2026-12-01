package wechat

import (
	"context"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/skip2/go-qrcode"

	"relaybot/adapters/wechat/coremgr"
)

// Console serves the WeChat-specific admin page: the supervised Core process,
// the account state and the login QR challenge. Login stays entirely inside
// the adapter. The host panel only mounts this handler under an authenticated
// path and links to it, so the platform never learns about QR codes or Core.
type Console struct {
	manager *coremgr.Manager
	page    *template.Template
}

func NewConsole(manager *coremgr.Manager) *Console {
	return &Console{
		manager: manager,
		page:    template.Must(template.New("wechat-console").Parse(consoleHTML)),
	}
}

func (c *Console) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if c == nil || c.manager == nil {
		http.Error(w, "微信适配器不可用", http.StatusServiceUnavailable)
		return
	}
	switch r.URL.Path {
	case "/", "":
		c.render(w, r)
	case "/qr":
		c.qr(w, r)
	default:
		http.NotFound(w, r)
	}
}

type consoleData struct {
	Enabled     bool
	Running     bool
	PID         int
	Restarts    int
	Addr        string
	LastError   string
	Online      bool
	AccountID   string
	AccountName string
	StatusError string
}

func (c *Console) render(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	runtime := c.manager.Status()
	data := consoleData{
		Enabled: c.manager.Enabled(), Running: runtime.Running, PID: runtime.PID,
		Restarts: runtime.Restarts, Addr: runtime.Addr, LastError: runtime.LastError,
	}
	if status, err := c.manager.LoginStatus(ctx); err != nil {
		data.StatusError = err.Error()
	} else {
		data.Online = status.Account.Online
		data.AccountID = status.Account.Username
		data.AccountName = status.Account.Nickname
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = c.page.Execute(w, data)
}

func (c *Console) qr(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 35*time.Second)
	defer cancel()
	code, err := c.manager.LoginQRCode(ctx)
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if len(code.Image) > 0 {
		mime := code.MIME
		if mime == "" {
			mime = "image/png"
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(code.Image)
		return
	}
	if strings.TrimSpace(code.Text) == "" {
		http.Error(w, "Core 没有返回二维码", http.StatusServiceUnavailable)
		return
	}
	image, err := qrcode.Encode(code.Text, qrcode.Medium, 360)
	if err != nil {
		http.Error(w, "生成二维码失败", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(image)
}

const consoleHTML = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
{{if not .Online}}<meta http-equiv="refresh" content="15">{{end}}
<title>微信适配器</title>
<style>
  body { margin: 0; font: 15px/1.6 system-ui, -apple-system, "Segoe UI", sans-serif; background: #f6f7f9; color: #1f2328; }
  main { max-width: 720px; margin: 40px auto; padding: 0 16px; }
  h1 { font-size: 22px; margin: 0 0 4px; }
  .sub { color: #656d76; margin-bottom: 24px; }
  .card { background: #fff; border: 1px solid #d8dee4; border-radius: 10px; padding: 20px; margin-bottom: 16px; }
  table { width: 100%; border-collapse: collapse; }
  th, td { text-align: left; padding: 6px 8px; border-bottom: 1px solid #eaeef2; }
  th { width: 120px; color: #656d76; font-weight: 500; }
  .mono { font-family: ui-monospace, SFMono-Regular, Consolas, monospace; }
  .ok { color: #1a7f37; }
  .warn { color: #9a6700; }
  .err { color: #cf222e; }
  .qr { display: flex; gap: 20px; align-items: center; flex-wrap: wrap; }
  .qr img { width: 220px; height: 220px; border: 1px solid #d8dee4; border-radius: 8px; background: #fff; }
  a { color: #0969da; }
</style>
</head>
<body>
<main>
  <h1>微信适配器</h1>
  <div class="sub">Core 进程与账号登录。登录、扫码和登出都在适配器内完成。<a href="/">返回面板</a></div>

  <div class="card">
    <h2>Core 进程</h2>
    <table>
      <tr><th>状态</th><td>{{if .Enabled}}{{if .Running}}<span class="ok">运行中</span>{{else}}<span class="warn">未运行</span>{{end}}{{else}}<span class="warn">未配置</span>{{end}}</td></tr>
      <tr><th>PID</th><td class="mono">{{.PID}}</td></tr>
      <tr><th>重启次数</th><td>{{.Restarts}}</td></tr>
      <tr><th>地址</th><td class="mono">{{.Addr}}</td></tr>
      {{if .LastError}}<tr><th>最近错误</th><td class="err">{{.LastError}}</td></tr>{{end}}
    </table>
  </div>

  <div class="card">
    <h2>账号</h2>
    {{if .StatusError}}<p class="err">{{.StatusError}}</p>{{end}}
    {{if .Online}}
      <p>已登录：<strong>{{.AccountName}}</strong> <span class="mono">{{.AccountID}}</span></p>
    {{else}}
      <div class="qr">
        <img src="qr" alt="微信登录二维码">
        <div>
          <p>用机器人的微信扫描二维码完成登录。</p>
          <p class="warn">等待登录，本页每 15 秒自动刷新。</p>
        </div>
      </div>
    {{end}}
  </div>
</main>
</body>
</html>`
