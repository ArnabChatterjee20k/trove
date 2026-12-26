// Package fakegoogle imitates the parts of the Google Drive API that
// Trove uses, in memory, so tests never need a real account.
package fakegoogle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// What the fake hands out and accepts.
const (
	Token        = "fake-access-token"
	RefreshToken = "fake-refresh-token"
	ClientID     = "fake-client"
	ClientSecret = "fake-client-secret"
	Email        = "owner@example.com"
)

// RootID is the ID of the account's top folder.
const RootID = "root-folder"

const pieceSize = 256 << 10

// Google is one fake account. Set the exported fields before the first request.
type Google struct {
	Limit    int64
	PageSize int

	mu      sync.Mutex
	mux     *http.ServeMux
	files   []*file
	uploads map[string]*upload
	nextID  int
	fail    *failure

	codes     map[string]signIn
	signedOut bool
	expired   bool // the access token
	refreshes int
}

type file struct {
	meta    metadata
	content []byte
}

type metadata struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Parents        []string  `json:"parents,omitempty"`
	MIMEType       string    `json:"mimeType"`
	Size           string    `json:"size,omitempty"`
	ModifiedTime   time.Time `json:"modifiedTime"`
	SHA256Checksum string    `json:"sha256Checksum,omitempty"`
}

type upload struct {
	meta    metadata
	total   int64
	content []byte
	done    *file
}

type failure struct {
	status int
	reason string
}

// New returns an empty account with 15 GB of space.
func New() *Google {
	g := &Google{Limit: 15 << 30, PageSize: 1000, uploads: map[string]*upload{}, codes: map[string]signIn{}, mux: http.NewServeMux()}
	g.mux.HandleFunc("GET /drive/v3/about", g.about)
	g.mux.HandleFunc("GET /drive/v3/files", g.list)
	g.mux.HandleFunc("GET /drive/v3/files/{id}", g.download)
	g.mux.HandleFunc("POST /upload/drive/v3/files", g.startUpload)
	g.mux.HandleFunc("PUT /upload/drive/v3/files", g.uploadPiece)
	return g
}

// ServeHTTP implements http.Handler.
func (g *Google) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch r.URL.Path {
	case "/o/oauth2/v2/auth":
		g.signIn(w, r)
		return
	case "/token":
		g.token(w, r)
		return
	}
	if g.signedOut || g.expired || r.Header.Get("Authorization") != "Bearer "+Token {
		writeError(w, http.StatusUnauthorized, "authError")
		return
	}
	if f := g.fail; f != nil {
		g.fail = nil
		writeError(w, f.status, f.reason)
		return
	}
	g.mux.ServeHTTP(w, r)
}

// AddFile puts a file in the account as if it was already there.
func (g *Google) AddFile(name string, content []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.store(metadata{
		Name: name, MIMEType: "application/octet-stream",
		ModifiedTime: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
	}, content)
}

// FailNext makes the next request fail.
func (g *Google) FailNext(status int, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fail = &failure{status, reason}
}

// ExpireUploads forgets every unfinished upload.
func (g *Google) ExpireUploads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.uploads)
}

func (g *Google) about(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"user": map[string]string{"permissionId": "account-1", "emailAddress": Email},
		"storageQuota": map[string]string{
			"limit": strconv.FormatInt(g.Limit, 10),
			"usage": strconv.FormatInt(g.used(), 10),
		},
	})
}

func (g *Google) list(w http.ResponseWriter, r *http.Request) {
	start := 0
	if token := r.URL.Query().Get("pageToken"); token != "" {
		n, err := strconv.Atoi(token)
		if err != nil || n < 0 || n > len(g.files) {
			writeError(w, http.StatusBadRequest, "invalid")
			return
		}
		start = n
	}
	end := min(start+g.PageSize, len(g.files))
	page := struct {
		Next  string     `json:"nextPageToken,omitempty"`
		Files []metadata `json:"files"`
	}{Files: []metadata{}}
	for _, f := range g.files[start:end] {
		page.Files = append(page.Files, f.meta)
	}
	if end < len(g.files) {
		page.Next = strconv.Itoa(end)
	}
	writeJSON(w, page)
}

func (g *Google) download(w http.ResponseWriter, r *http.Request) {
	for _, f := range g.files {
		if f.meta.ID != r.PathValue("id") {
			continue
		}
		if r.URL.Query().Get("alt") == "media" {
			_, _ = w.Write(f.content)
		} else {
			writeJSON(w, f.meta)
		}
		return
	}
	writeError(w, http.StatusNotFound, "notFound")
}

func (g *Google) startUpload(w http.ResponseWriter, r *http.Request) {
	var meta metadata
	total, err := strconv.ParseInt(r.Header.Get("X-Upload-Content-Length"), 10, 64)
	if err != nil || json.NewDecoder(r.Body).Decode(&meta) != nil || r.URL.Query().Get("uploadType") != "resumable" {
		writeError(w, http.StatusBadRequest, "badRequest")
		return
	}
	if g.used()+total > g.Limit {
		writeError(w, http.StatusForbidden, "storageQuotaExceeded")
		return
	}
	id := g.newID("upload")
	g.uploads[id] = &upload{meta: meta, total: total}
	w.Header().Set("Location", "http://"+r.Host+"/upload/drive/v3/files?uploadType=resumable&upload_id="+id)
}

func (g *Google) uploadPiece(w http.ResponseWriter, r *http.Request) {
	u := g.uploads[r.URL.Query().Get("upload_id")]
	if u == nil {
		writeError(w, http.StatusNotFound, "notFound")
		return
	}
	piece, err := io.ReadAll(r.Body)
	if err != nil {
		return
	}
	contentRange := r.Header.Get("Content-Range")
	if contentRange != fmt.Sprintf("bytes */%d", u.total) {
		start := int64(len(u.content))
		end := start + int64(len(piece))
		want := fmt.Sprintf("bytes %d-%d/%d", start, end-1, u.total)
		if contentRange != want || end > u.total || (end < u.total && len(piece)%pieceSize != 0) {
			writeError(w, http.StatusBadRequest, "badRequest")
			return
		}
		u.content = append(u.content, piece...)
	}
	if received := int64(len(u.content)); received < u.total {
		if received > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", received-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	if u.done == nil {
		u.done = g.store(u.meta, u.content)
	}
	writeJSON(w, u.done.meta)
}

func (g *Google) store(meta metadata, content []byte) *file {
	sum := sha256.Sum256(content)
	meta.ID = g.newID("file")
	meta.Size = strconv.Itoa(len(content))
	meta.SHA256Checksum = hex.EncodeToString(sum[:])
	if len(meta.Parents) == 0 {
		meta.Parents = []string{RootID}
	}
	f := &file{meta: meta, content: content}
	g.files = append(g.files, f)
	return f
}

func (g *Google) used() int64 {
	var n int64
	for _, f := range g.files {
		n += int64(len(f.content))
	}
	return n
}

func (g *Google) newID(kind string) string {
	g.nextID++
	return fmt.Sprintf("%s-%d", kind, g.nextID)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
		"code": status, "message": strings.TrimSpace(reason), "errors": []map[string]string{{"reason": reason}},
	}})
}
