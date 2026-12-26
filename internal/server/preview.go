package server

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"trove/internal/storage"
)

// previews lists what a browser may show, and as which type. Files that can run
// code, such as web pages and SVG pictures, must never be here: they would run
// as Trove itself.
var previews = map[string]struct{ kind, as string }{
	"image/jpeg":       {"image", "image/jpeg"},
	"image/png":        {"image", "image/png"},
	"image/gif":        {"image", "image/gif"},
	"image/webp":       {"image", "image/webp"},
	"image/avif":       {"image", "image/avif"},
	"video/mp4":        {"video", "video/mp4"},
	"video/webm":       {"video", "video/webm"},
	"video/quicktime":  {"video", "video/mp4"}, // iPhone videos; most play as MP4
	"audio/mpeg":       {"audio", "audio/mpeg"},
	"audio/mp4":        {"audio", "audio/mp4"},
	"audio/x-m4a":      {"audio", "audio/mp4"},
	"audio/ogg":        {"audio", "audio/ogg"},
	"audio/wav":        {"audio", "audio/wav"},
	"audio/x-wav":      {"audio", "audio/wav"},
	"audio/flac":       {"audio", "audio/flac"},
	"application/pdf":  {"page", "application/pdf"},
	"text/plain":       {"page", "text/plain; charset=utf-8"},
	"text/markdown":    {"page", "text/plain; charset=utf-8"},
	"text/csv":         {"page", "text/plain; charset=utf-8"},
	"application/json": {"page", "text/plain; charset=utf-8"},
}

// preview passes a file through for the browser to show. Players ask for parts
// of it, to start and skip without loading everything.
func (s *server) preview(w http.ResponseWriter, r *http.Request) {
	accountID, fileID := r.PathValue("account"), r.PathValue("file")
	file, err := s.Store.File(r.Context(), accountID, fileID)
	if err != nil {
		openError(w, err)
		return
	}
	shown, ok := previews[file.MIMEType]
	if !ok {
		writeError(w, http.StatusConflict, "This file can only be downloaded.")
		return
	}
	adapter, err := s.adapterByID(r.Context(), accountID)
	if err != nil {
		openError(w, err)
		return
	}
	h := w.Header()
	h.Set("Accept-Ranges", "bytes")
	h.Set("Cache-Control", "no-store")
	offset, length, isPart := readRange(r.Header.Get("Range"))
	if !isPart {
		content, size, err := adapter.Open(r.Context(), fileID)
		if err != nil {
			openError(w, err)
			return
		}
		defer func() { _ = content.Close() }()
		h.Set("Content-Type", shown.as)
		if size >= 0 {
			h.Set("Content-Length", strconv.FormatInt(size, 10))
		}
		passOn(r.Context(), w, content, size)
		return
	}
	content, total, err := adapter.OpenPart(r.Context(), fileID, offset, length)
	if errors.Is(err, storage.ErrBadPart) {
		writeError(w, http.StatusRequestedRangeNotSatisfiable, "The file is shorter than that.")
		return
	}
	if err != nil {
		openError(w, err)
		return
	}
	defer func() { _ = content.Close() }()
	if length < 0 || length > total-offset {
		length = total - offset
	}
	h.Set("Content-Type", shown.as)
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, total))
	w.WriteHeader(http.StatusPartialContent)
	passOn(r.Context(), w, content, length)
}

// readRange understands "bytes=5-" and "bytes=5-9". Anything else may be
// answered with the whole file.
func readRange(header string) (offset, length int64, ok bool) {
	part, isBytes := strings.CutPrefix(header, "bytes=")
	from, to, isRange := strings.Cut(part, "-")
	first, err := strconv.ParseUint(from, 10, 62)
	if !isBytes || !isRange || err != nil {
		return 0, 0, false
	}
	if to == "" {
		return int64(first), -1, true
	}
	last, err := strconv.ParseUint(to, 10, 62)
	if err != nil || last < first {
		return 0, 0, false
	}
	return int64(first), int64(last-first) + 1, true
}
