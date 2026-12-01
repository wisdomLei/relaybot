package web

import (
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"relaybot/internal/store"
)

// maxAssetSize caps a single console asset. Archive images are at most a few
// megabytes; the cap keeps a bad plugin path from streaming something huge.
const maxAssetSize = 64 << 20

// handlePluginConsoleAsset streams a file from the plugin's data directory.
// Images never pass through the plugin capability channel (whose inline limit
// is 256 KiB); the plugin only reports a relative path such as blobs/<id>.bin.
func (s *Server) handlePluginConsoleAsset(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session
	pluginID := r.PathValue("id")
	if _, found, err := s.store.GetPlugin(r.Context(), pluginID); err != nil || !found {
		http.NotFound(w, r)
		return
	}
	relative, ok := normalizeAssetPath(r.URL.Query().Get("path"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	root, err := os.OpenRoot(filepath.Join(s.cfg.PluginsDir, pluginID, "data"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer root.Close()

	info, err := root.Lstat(relative)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if info.Size() <= 0 {
		http.NotFound(w, r)
		return
	}
	if info.Size() > maxAssetSize {
		http.Error(w, "图片过大", http.StatusRequestEntityTooLarge)
		return
	}

	file, err := root.Open(relative)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() <= 0 || stat.Size() > maxAssetSize {
		http.NotFound(w, r)
		return
	}

	head := make([]byte, 512)
	n, readErr := io.ReadFull(file, head)
	if readErr != nil && readErr != io.ErrUnexpectedEOF && readErr != io.EOF {
		http.Error(w, "无法读取图片", http.StatusInternalServerError)
		return
	}
	contentType := http.DetectContentType(head[:n])
	if !strings.HasPrefix(contentType, "image/") {
		http.Error(w, "不是图片文件", http.StatusUnsupportedMediaType)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "无法读取图片", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=300")
	http.ServeContent(w, r, relative, stat.ModTime(), file)
}

// normalizeAssetPath accepts only clean slash-separated relative paths.
func normalizeAssetPath(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 512 {
		return "", false
	}
	if strings.ContainsAny(raw, "\x00\\:") || strings.HasPrefix(raw, "/") {
		return "", false
	}
	if filepath.IsAbs(raw) || filepath.VolumeName(raw) != "" {
		return "", false
	}
	if path.Clean(raw) != raw {
		return "", false
	}
	for _, segment := range strings.Split(raw, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") {
			return "", false
		}
	}
	return raw, true
}
