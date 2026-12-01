package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"relaybot/internal/domain"
	"relaybot/internal/security"
	"relaybot/internal/store"
)

//go:embed assets/*.js
var assetFS embed.FS

const (
	consoleRPCBodyLimit = 64 << 10
	consoleRPCBatchMax  = 100
	consoleQueryLimit   = 4 << 10
	consoleHTMLMax      = 200 << 10
	// consoleAssetTTL bounds how long a signed asset URL embedded in a
	// sandboxed workbench stays readable without the session cookie.
	consoleAssetTTL = 10 * time.Minute
)

// authAsset accepts either a normal admin session or a short-lived signature
// carried by the URL. The workbench iframe is sandboxed without
// allow-same-origin, so its image requests are cross-site and browsers do not
// attach the SameSite=Strict session cookie. Signed URLs keep the images
// private without weakening the cookie.
func (s *Server) authAsset(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if session, ok := s.session(r); ok {
			next(w, r, session)
			return
		}
		if !s.validAssetSignature(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r, store.AdminSession{})
	}
}

func (s *Server) assetKeyBytes() []byte {
	s.assetMu.Lock()
	defer s.assetMu.Unlock()
	if len(s.assetKey) == 0 {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil
		}
		s.assetKey = key
	}
	return s.assetKey
}

func (s *Server) assetSignature(pluginID, assetPath string, expires int64) string {
	key := s.assetKeyBytes()
	if len(key) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = fmt.Fprintf(mac, "%s\n%s\n%d", pluginID, assetPath, expires)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validAssetSignature(r *http.Request) bool {
	assetPath, ok := normalizeAssetPath(r.URL.Query().Get("path"))
	if !ok {
		return false
	}
	expires, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("exp")), 10, 64)
	if err != nil {
		return false
	}
	now := time.Now().Unix()
	if expires < now-60 || expires > now+int64(consoleAssetTTL/time.Second)+60 {
		return false
	}
	provided := strings.TrimSpace(r.URL.Query().Get("sig"))
	if provided == "" {
		return false
	}
	expected := s.assetSignature(r.PathValue("id"), assetPath, expires)
	return expected != "" && security.EqualToken(provided, expected)
}

// signConsoleAssetURLs appends exp/sig to every console asset URL in the
// fragment. The URLs are relative and percent-encoded, so the path value ends
// at the next quote, ampersand, whitespace or tag boundary.
func (s *Server) signConsoleAssetURLs(pluginID, fragment string) string {
	prefix := "/plugins/" + pluginID + "/console/asset?path="
	expires := time.Now().Add(consoleAssetTTL).Unix()
	var out strings.Builder
	rest := fragment
	for {
		index := strings.Index(rest, prefix)
		if index < 0 {
			out.WriteString(rest)
			return out.String()
		}
		out.WriteString(rest[:index+len(prefix)])
		rest = rest[index+len(prefix):]
		end := strings.IndexAny(rest, "\"'& \t\r\n<>")
		if end < 0 {
			end = len(rest)
		}
		encoded := rest[:end]
		rest = rest[end:]
		decoded, err := url.QueryUnescape(encoded)
		if err != nil {
			out.WriteString(encoded)
			continue
		}
		if _, ok := normalizeAssetPath(decoded); !ok {
			out.WriteString(encoded)
			continue
		}
		signature := s.assetSignature(pluginID, decoded, expires)
		if signature == "" {
			out.WriteString(encoded)
			continue
		}
		out.WriteString(encoded)
		out.WriteString("&amp;exp=")
		out.WriteString(strconv.FormatInt(expires, 10))
		out.WriteString("&amp;sig=")
		out.WriteString(signature)
	}
}

// manifestConsole returns the self-rendered console declaration of a plugin.
func manifestConsole(plugin domain.Plugin) (domain.PluginConsole, bool) {
	if strings.TrimSpace(plugin.ManifestJSON) == "" {
		return domain.PluginConsole{}, false
	}
	var manifest domain.PluginManifest
	if err := json.Unmarshal([]byte(plugin.ManifestJSON), &manifest); err != nil || manifest.Console == nil {
		return domain.PluginConsole{}, false
	}
	if !strings.EqualFold(strings.TrimSpace(manifest.Console.Mode), "html") {
		return domain.PluginConsole{}, false
	}
	return *manifest.Console, true
}

func (s *Server) handleConsoleBridgeScript(w http.ResponseWriter, r *http.Request, _ store.AdminSession) {
	data, err := assetFS.ReadFile("assets/console_bridge.js")
	if err != nil {
		http.Error(w, "bridge unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	// The template appends the host version, so a long cache is safe and an
	// upgraded host never keeps running the previous bridge code.
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	_, _ = w.Write(data)
}

// handlePluginConsoleUI renders the plugin-owned workbench document. The HTML
// fragment is produced by the plugin's "ui" admin action and wrapped in a host
// shell that provides the postMessage bridge.
func (s *Server) handlePluginConsoleUI(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("id")
	plugin, found, err := s.store.GetPlugin(r.Context(), pluginID)
	if err != nil || !found {
		http.Error(w, "插件不存在", http.StatusNotFound)
		return
	}
	if _, ok := manifestConsole(plugin); !ok {
		http.Error(w, "插件没有声明自绘工作台", http.StatusNotFound)
		return
	}
	query := r.URL.RawQuery
	if len(query) > consoleQueryLimit {
		query = query[:consoleQueryLimit]
	}
	response, err := s.pluginAdmin(r.Context(), pluginID, domain.AdminRequest{
		Action: "ui", Query: query, Actor: session.Actor,
	})
	if err != nil {
		s.writePluginUIShell(w, r, consoleErrorFragment("工作台加载失败："+s.publicError(err)))
		return
	}
	if len(response.HTML) > consoleHTMLMax {
		s.writePluginUIShell(w, r, consoleErrorFragment("工作台页面过大，请减少每页记录数后重试。"))
		return
	}
	if strings.TrimSpace(response.HTML) == "" {
		s.writePluginUIShell(w, r, consoleErrorFragment("插件没有返回工作台内容。"))
		return
	}
	s.writePluginUIShell(w, r, s.signConsoleAssetURLs(pluginID, response.HTML))
}

func (s *Server) writePluginUIShell(w http.ResponseWriter, r *http.Request, fragment string) {
	bridge, err := assetFS.ReadFile("assets/console_frame_bridge.js")
	if err != nil {
		http.Error(w, "bridge unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", s.consoleCSP(r))
	w.Header().Set("X-Frame-Options", "SAMEORIGIN")
	w.Header().Set("Cache-Control", "no-store")
	var buffer bytes.Buffer
	buffer.WriteString("<!doctype html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\">")
	buffer.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">")
	buffer.WriteString("<title>插件工作台</title><style>")
	buffer.WriteString(pluginUIBaseCSS)
	buffer.WriteString("</style></head><body><script>")
	buffer.WriteString(safeInlineScript(string(bridge)))
	buffer.WriteString("</script>")
	buffer.WriteString(fragment)
	buffer.WriteString("</body></html>")
	_, _ = w.Write(buffer.Bytes())
}

// consoleCSP locks the sandboxed document down: no network of any kind, only
// inline styling/scripting, and images from the host origin (the asset route).
// The document has an opaque origin, so 'self' is not used for img-src.
func (s *Server) consoleCSP(r *http.Request) string {
	origin := s.requestOrigin(r)
	imgSrc := "'self' data:"
	frameAncestors := "'self'"
	if origin != "" {
		imgSrc = origin + " data:"
		frameAncestors = origin
	}
	return "sandbox allow-scripts; default-src 'none'; img-src " + imgSrc +
		"; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'" +
		"; form-action 'none'; object-src 'none'; frame-src 'none'; frame-ancestors " + frameAncestors
}

func (s *Server) requestOrigin(r *http.Request) string {
	if strings.TrimSpace(s.cfg.PublicBaseURL) != "" {
		if parsed, err := url.Parse(s.cfg.PublicBaseURL); err == nil && parsed.Scheme != "" && parsed.Host != "" {
			return parsed.Scheme + "://" + parsed.Host
		}
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	var cleaned strings.Builder
	for _, character := range host {
		if character == ':' || character == '.' || character == '[' || character == ']' || character == '-' ||
			(character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') {
			cleaned.WriteRune(character)
		}
	}
	host = cleaned.String()
	if host == "" {
		return ""
	}
	return scheme + "://" + host
}

const pluginUIBaseCSS = `*,:before,:after{box-sizing:border-box}
html,body{margin:0;padding:0}
body{background:#f6f7f9;color:#1c1e21;font-family:system-ui,-apple-system,"Segoe UI","Microsoft YaHei",sans-serif;-webkit-text-size-adjust:100%}
a{color:#2563eb}
button,input,select{font:inherit}
@media (prefers-color-scheme:dark){body{background:#111318;color:#e6e8ec}a{color:#6ea8fe}}`

func consoleErrorFragment(message string) string {
	return `<div style="max-width:720px;margin:48px auto;padding:0 20px;font:14px/1.6 system-ui,sans-serif">` +
		`<div style="padding:14px 16px;border-radius:10px;background:rgba(220,38,38,.12);color:#dc2626">` +
		html.EscapeString(message) + `</div></div>`
}

func safeInlineScript(script string) string {
	return strings.ReplaceAll(script, "</script", `<\/script`)
}

type consoleRPCRequest struct {
	Version string   `json:"version"`
	Action  string   `json:"action"`
	Scope   string   `json:"scope"`
	ID      string   `json:"id"`
	IDs     []string `json:"ids"`
	Tag     string   `json:"tag"`
	Tags    []string `json:"tags"`
	Status  string   `json:"status"`
	Limit   int      `json:"limit"`
	Offset  int      `json:"offset"`
	Actor   string   `json:"actor"`
}

// authJSON authenticates JSON console RPC calls. Form handlers keep using
// auth; this wrapper only accepts the CSRF token as a request header.
func (s *Server) authJSON(next authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.session(r)
		if !ok {
			writeConsoleRPCError(w, http.StatusUnauthorized, "登录已失效，请刷新页面")
			return
		}
		if !sameOrigin(r) {
			writeConsoleRPCError(w, http.StatusForbidden, "请求来源不被接受")
			return
		}
		if !security.EqualToken(strings.TrimSpace(r.Header.Get("X-CSRF-Token")), session.CSRF) {
			writeConsoleRPCError(w, http.StatusForbidden, "CSRF 校验失败，请刷新页面")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, consoleRPCBodyLimit)
		next(w, r, session)
	}
}

func writeConsoleRPCError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": message})
}

func (s *Server) handlePluginConsoleRPC(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("id")
	plugin, found, err := s.store.GetPlugin(r.Context(), pluginID)
	if err != nil || !found {
		writeConsoleRPCError(w, http.StatusNotFound, "插件不存在")
		return
	}
	if _, ok := manifestConsole(plugin); !ok {
		writeConsoleRPCError(w, http.StatusNotFound, "插件没有声明自绘工作台")
		return
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var body consoleRPCRequest
	if err := decoder.Decode(&body); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeConsoleRPCError(w, http.StatusRequestEntityTooLarge, "请求过大")
			return
		}
		writeConsoleRPCError(w, http.StatusBadRequest, "无法解析控制台请求")
		return
	}
	action := strings.ToLower(strings.TrimSpace(body.Action))
	switch action {
	case "scopes", "entries", "approve", "reject", "delete", "tags":
	default:
		writeConsoleRPCError(w, http.StatusBadRequest, "未知的控制台操作")
		return
	}
	request := domain.AdminRequest{
		Action: action,
		Scope:  strings.TrimSpace(body.Scope),
		Status: normalizeConsoleStatus(body.Status),
		Tag:    strings.TrimSpace(body.Tag),
		// The actor is always the authenticated session, never the client value.
		Actor: session.Actor,
	}
	if len(request.Scope) > 128 {
		request.Scope = ""
	}
	if len([]rune(request.Tag)) > 64 {
		request.Tag = ""
	}
	switch action {
	case "entries":
		request.Limit = clampInt(body.Limit, 0, 200)
		request.Offset = clampInt(body.Offset, 0, 100000)
	case "approve", "reject", "delete":
		ids := consoleEntryIDs(append([]string{body.ID}, body.IDs...))
		if len(ids) == 0 {
			writeConsoleRPCError(w, http.StatusBadRequest, "请至少选择一条记录")
			return
		}
		if len(ids) > consoleRPCBatchMax {
			writeConsoleRPCError(w, http.StatusBadRequest, fmt.Sprintf("一次最多处理 %d 条记录", consoleRPCBatchMax))
			return
		}
		if len(ids) == 1 {
			request.ID = ids[0]
		} else {
			request.IDs = ids
		}
	case "tags":
		request.ID = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(body.ID), "#"))
		if request.ID == "" {
			writeConsoleRPCError(w, http.StatusBadRequest, "缺少记录编号")
			return
		}
		for _, value := range body.Tags {
			tag := strings.TrimSpace(value)
			if tag == "" {
				continue
			}
			if len([]rune(tag)) > 32 || len(request.Tags) >= 16 {
				writeConsoleRPCError(w, http.StatusBadRequest, "标签无效")
				return
			}
			request.Tags = append(request.Tags, tag)
		}
		if len(request.Tags) == 0 {
			writeConsoleRPCError(w, http.StatusBadRequest, "至少需要一个标签")
			return
		}
	}

	response, callErr := s.pluginAdmin(r.Context(), pluginID, request)
	auditConsoleRPC(r.Context(), s, session.Actor, pluginID, action, request)
	if callErr != nil {
		writeConsoleRPCPayload(w, false, response, s.publicError(callErr))
		return
	}
	writeConsoleRPCPayload(w, true, response, "")
}

func auditConsoleRPC(ctx context.Context, s *Server, actor, pluginID, action string, request domain.AdminRequest) {
	switch action {
	case "approve", "reject", "delete":
		detail := request.ID
		if len(request.IDs) > 0 {
			detail = fmt.Sprintf("%d 条", len(request.IDs))
		}
		_ = s.store.AddAudit(ctx, actor, "plugin.console.rpc."+action, pluginID, detail)
	case "tags":
		_ = s.store.AddAudit(ctx, actor, "plugin.console.rpc.tags", pluginID, request.ID)
	}
}

func writeConsoleRPCPayload(w http.ResponseWriter, ok bool, response domain.AdminResponse, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok": ok, "response": response, "error": message,
	})
}

func clampInt(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
