package desktop

import (
	"html/template"
	"net/http"
	"strconv"
)

// configPageData drives the small embedded bootstrap and settings pages.
type configPageData struct {
	Title       string
	Subtitle    string
	Action      string
	Token       string
	DataDir     string
	ShowDataDir bool
	Port        int
	Auto        bool
	Error       string
	Status      string
	Done        bool
	SubmitLabel string
	Hint        string
}

var configPageTemplate = template.Must(template.New("config").Parse(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
:root { color-scheme: light dark; --bg:#f4f6f9; --card:#ffffff; --text:#18222d; --muted:#5f6b78; --line:#d8dee7; --accent:#2563eb; --accent-text:#ffffff; --error:#b42318; --ok:#087443; }
@media (prefers-color-scheme: dark) {
  :root { --bg:#0f141a; --card:#171e26; --text:#e7edf3; --muted:#9aa7b4; --line:#2b3845; --accent:#3b82f6; --error:#f97066; --ok:#3ddc97; }
}
* { box-sizing: border-box; }
body { margin:0; min-height:100vh; display:flex; align-items:center; justify-content:center; padding:24px;
  background:var(--bg); color:var(--text); font:15px/1.55 "Segoe UI", system-ui, sans-serif; }
.card { width:100%; max-width:520px; background:var(--card); border:1px solid var(--line); border-radius:14px;
  padding:28px 30px 24px; box-shadow:0 12px 40px rgba(0,0,0,.08); }
h1 { font-size:22px; margin:0 0 6px; letter-spacing:.2px; }
.sub { color:var(--muted); margin:0 0 20px; font-size:13.5px; }
label { display:block; font-weight:600; margin:16px 0 6px; font-size:13.5px; }
input[type=text], input[type=number] { width:100%; padding:10px 12px; border:1px solid var(--line); border-radius:8px;
  background:transparent; color:inherit; font:inherit; }
input[type=text]:focus, input[type=number]:focus { outline:2px solid var(--accent); outline-offset:1px; }
.modes { display:flex; gap:18px; margin-top:8px; }
.modes label { display:flex; align-items:center; gap:7px; font-weight:500; margin:0; }
button { width:100%; margin-top:22px; padding:11px 14px; border:0; border-radius:9px; background:var(--accent);
  color:var(--accent-text); font:600 15px/1.2 inherit; cursor:pointer; }
button:hover { filter:brightness(1.06); }
.hint { color:var(--muted); font-size:12.5px; margin:16px 0 0; }
.error, .ok { margin:14px 0 0; padding:10px 12px; border-radius:8px; font-size:13.5px; }
.error { color:var(--error); border:1px solid currentColor; background:color-mix(in srgb, currentColor 8%, transparent); }
.ok { color:var(--ok); border:1px solid currentColor; background:color-mix(in srgb, currentColor 8%, transparent); }
.portrow { display:flex; align-items:center; gap:10px; margin-top:10px; }
.portrow input[type=number] { flex:0 0 130px; }
</style>
</head>
<body>
<main class="card">
  <h1>{{.Title}}</h1>
  <p class="sub">{{.Subtitle}}</p>
  {{if .Error}}<div class="error">{{.Error}}</div>{{end}}
  {{if .Status}}<div class="ok">{{.Status}}</div>{{end}}
  {{if not .Done}}
  <form method="post" action="{{.Action}}">
    <input type="hidden" name="token" value="{{.Token}}">
    {{if .ShowDataDir}}
    <label for="data_dir">数据目录</label>
    <input id="data_dir" type="text" name="data_dir" value="{{.DataDir}}" spellcheck="false" autocomplete="off">
    {{end}}
    <label>面板监听端口</label>
    <div class="modes">
      <label><input type="radio" name="mode" value="fixed" {{if not .Auto}}checked{{end}}> 固定端口</label>
      <label><input type="radio" name="mode" value="auto" {{if .Auto}}checked{{end}}> 自动选择空闲端口</label>
    </div>
    <div class="portrow">
      <input type="number" name="port" min="1" max="65535" value="{{.Port}}">
      <span class="hint" style="margin:0">默认 8090</span>
    </div>
    <button type="submit">{{if .SubmitLabel}}{{.SubmitLabel}}{{else}}保存并启动{{end}}</button>
  </form>
  {{end}}
  {{if .Hint}}<p class="hint">{{.Hint}}</p>{{end}}
</main>
</body>
</html>`))

func renderConfigPage(w http.ResponseWriter, data configPageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	if err := configPageTemplate.Execute(w, data); err != nil {
		http.Error(w, "template error", http.StatusInternalServerError)
	}
}

// defaultListenPort is the numeric form of DefaultListen, so the pages'
// fallbacks stay in step with internal/config instead of repeating the number.
var defaultListenPort = func() int {
	port, err := ListenPort(DefaultListen)
	if err != nil {
		return 0
	}
	return port
}()

func portFromListen(listen string) (int, bool) {
	if IsAutoListen(listen) {
		return defaultListenPort, true
	}
	port, err := ListenPort(listen)
	if err != nil {
		return defaultListenPort, false
	}
	return port, false
}

func parsePort(value string) (int, error) {
	port, err := strconv.Atoi(value)
	if err != nil {
		return 0, err
	}
	return port, nil
}
