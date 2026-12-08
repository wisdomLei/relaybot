package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/store"
)

// MediaStore is the read side of the host media directory the panel needs. The
// host's blobstore satisfies it; the console only ever reads bytes.
type MediaStore interface {
	Stat(id string) (channel.Blob, error)
	Open(ctx context.Context, id string) (io.ReadCloser, error)
}

var (
	// blobIDPattern mirrors the ID shape blobstore generates. The panel checks
	// it before the store is touched, so a crafted path never reaches the
	// filesystem even if the store's own guard changes.
	blobIDPattern = regexp.MustCompile(`^blob_[0-9a-f]{32}$`)
	// mimePattern accepts only a bare type/subtype. Anything else (parameters
	// with newlines, for instance) falls back to octet-stream.
	mimePattern = regexp.MustCompile(`^[A-Za-z0-9!#$&^_.+-]+/[A-Za-z0-9!#$&^_.+-]+$`)
)

// SetMediaStore injects the host media directory served by GET /media/{blobId}.
func (s *Server) SetMediaStore(media MediaStore) {
	if s == nil {
		return
	}
	s.media = media
}

// handleMedia streams one blob to a logged-in administrator. Unknown, expired
// and malformed IDs all answer 404 so the route cannot be used to probe the
// media directory.
func (s *Server) handleMedia(w http.ResponseWriter, r *http.Request, _ store.AdminSession) {
	id := strings.TrimSpace(r.PathValue("blobId"))
	if s.media == nil || !blobIDPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	blob, err := s.media.Stat(id)
	if err != nil {
		s.logger.Debug("media stat failed", "blob", id, "error", err)
		http.NotFound(w, r)
		return
	}
	reader, err := s.media.Open(r.Context(), id)
	if err != nil {
		s.logger.Debug("media open failed", "blob", id, "error", err)
		http.NotFound(w, r)
		return
	}
	defer func() { _ = reader.Close() }()

	contentType := safeContentType(blob.MIME)
	disposition := "attachment"
	// Only images may be displayed in place, and only when the row's preview
	// asks for it. Everything else downloads, which together with nosniff
	// keeps stored HTML or SVG from executing in the console's origin.
	if strings.HasPrefix(contentType, "image/") && r.URL.Query().Get("inline") == "1" {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", contentDisposition(disposition, blob.Name, id, contentType))
	w.Header().Set("Cache-Control", "private, max-age=300")
	if _, err := io.Copy(w, reader); err != nil {
		s.logger.Debug("media copy failed", "blob", id, "error", err)
	}
}

// mediaView is one blob-backed attachment rendered inside a message row.
type mediaView struct {
	BlobID    string
	Name      string
	MIME      string
	SizeText  string
	IsImage   bool
	URL       string
	InlineURL string
}

// messageMedia extracts the blob attachments of a stored message. Rows written
// by an older host, or with unparsable segments, simply render no media: a
// single bad row must never break the whole page.
func messageMedia(segmentsJSON string) []mediaView {
	segmentsJSON = strings.TrimSpace(segmentsJSON)
	if segmentsJSON == "" {
		return nil
	}
	var segments []channel.Segment
	if err := json.Unmarshal([]byte(segmentsJSON), &segments); err != nil {
		return nil
	}
	views := make([]mediaView, 0, len(segments))
	seen := make(map[string]bool)
	for _, segment := range segments {
		media := segment.Media
		if media == nil || media.Source != channel.MediaSourceBlob {
			continue
		}
		id := strings.TrimSpace(media.BlobID)
		if !blobIDPattern.MatchString(id) || seen[id] {
			continue
		}
		seen[id] = true
		name := sanitizeFilename(media.Name)
		if name == "" {
			name = id
		}
		contentType := safeContentType(media.MIME)
		views = append(views, mediaView{
			BlobID:    id,
			Name:      name,
			MIME:      contentType,
			SizeText:  formatBytes(media.Size),
			IsImage:   strings.HasPrefix(contentType, "image/"),
			URL:       "/media/" + id,
			InlineURL: "/media/" + id + "?inline=1",
		})
	}
	if len(views) == 0 {
		return nil
	}
	return views
}

func safeContentType(value string) string {
	value = strings.TrimSpace(value)
	if !mimePattern.MatchString(value) {
		return "application/octet-stream"
	}
	return value
}

// contentDisposition builds the header through mime.FormatMediaType so quoting
// and RFC 2231 encoding are handled by the standard library. The filename is
// sanitised first: a name reported by an adapter is untrusted input.
func contentDisposition(kind, name, id, contentType string) string {
	cleaned := sanitizeFilename(name)
	if cleaned == "" {
		cleaned = id + extensionFor(contentType)
	}
	if header := mime.FormatMediaType(kind, map[string]string{"filename": cleaned}); header != "" {
		return header
	}
	return kind
}

// sanitizeFilename keeps only a bare, printable file name: no directory part,
// no control characters and nothing that could terminate the header value.
func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = strings.ReplaceAll(name, `\`, "/")
	name = path.Base(name)
	var builder strings.Builder
	for _, character := range name {
		switch {
		case character < 0x20 || character == 0x7f:
			// Drop control characters, including CR and LF.
		case character == '"' || character == '/' || character == '\\':
			builder.WriteRune('_')
		default:
			builder.WriteRune(character)
		}
	}
	cleaned := strings.Trim(strings.TrimSpace(builder.String()), ".")
	runes := []rune(cleaned)
	if len(runes) > 120 {
		cleaned = string(runes[:120])
	}
	if cleaned == "." || cleaned == ".." {
		return ""
	}
	return cleaned
}

func extensionFor(contentType string) string {
	if extensions, err := mime.ExtensionsByType(contentType); err == nil && len(extensions) > 0 {
		return extensions[0]
	}
	return ""
}

func formatBytes(size int64) string {
	switch {
	case size <= 0:
		return "—"
	case size < 1024:
		return strconv.FormatInt(size, 10) + " B"
	case size < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(size)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
	}
}
