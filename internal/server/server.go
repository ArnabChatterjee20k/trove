// Package server is Trove's web server: the API and the web app.
package server

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

// Config is what the server needs to run.
type Config struct {
	App      fs.FS // the built web app
	Store    *store.Store
	Password string
	Now      func() time.Time
	// Google is nil until its client ID and secret are set.
	Google storage.Provider
	// PublicURL is the only address Google may return to after a sign-in.
	PublicURL *url.URL
	// ThumbnailTime is how long one thumbnail may take. Stuck ones would use up
	// the browser's connections.
	ThumbnailTime time.Duration
	// Background ends work that no request waits for.
	Background context.Context
	// CopyEvery is how often second copies are brought up to date by themselves;
	// 0 means never.
	CopyEvery time.Duration
	// Wait pauses before trying again.
	Wait func(ctx context.Context, d time.Duration) error
}

type server struct {
	Config
	guard    guard
	signIns  signIns
	adapters adapters
	syncs    locks    // by account ID
	uploads  locks    // by upload ID
	starts   locks    // by the file being uploaded
	folders  locks    // by parent and name
	lost     sync.Map // accounts where a folder may have been made without an answer
	finding  locks    // by account, while looking for lost folders
	copies   copier
	choices  locks         // by folder, while a second copy is set up
	pieces   chan struct{} // limits how many pieces are in memory
}

// New serves the API under /api and the web app everywhere else.
func New(config Config) http.Handler {
	s := &server{Config: config, pieces: make(chan struct{}, maxPieces)}

	if config.CopyEvery > 0 {
		go s.copyRegularly()
	}

	private := http.NewServeMux()
	private.HandleFunc("GET /api/session", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	private.HandleFunc("GET /api/accounts", s.listAccounts)
	private.HandleFunc("DELETE /api/accounts/{id}", s.disconnect)
	private.HandleFunc("GET /api/accounts/{account}/files/{file}/content", s.download)
	private.HandleFunc("GET /api/accounts/{account}/files/{file}/versions", s.listVersions)
	private.HandleFunc("GET /api/accounts/{account}/files/{file}/versions/{version}", s.downloadVersion)
	private.HandleFunc("GET /api/accounts/{account}/files/{file}/zip", s.downloadFolder)
	private.HandleFunc("GET /api/accounts/{account}/files/{file}/preview", s.preview)
	private.HandleFunc("GET /api/accounts/{account}/files/{file}/thumbnail", s.thumbnail)
	private.HandleFunc("PATCH /api/accounts/{account}/files/{file}", s.changeFile)
	private.HandleFunc("DELETE /api/accounts/{account}/files/{file}", s.trashFile)
	private.HandleFunc("POST /api/accounts/{account}/files/{file}/restore", s.restoreFile)
	private.HandleFunc("GET /api/trash", s.listTrash)
	private.HandleFunc("GET /api/files", s.listFiles)
	private.HandleFunc("GET /api/search", s.search)
	private.HandleFunc("POST /api/folders", s.makeFolder)
	private.HandleFunc("POST /api/uploads", s.startUpload)
	private.HandleFunc("GET /api/uploads/{id}", s.uploadProgress)
	private.HandleFunc("PUT /api/uploads/{id}", s.uploadPiece)
	private.HandleFunc("DELETE /api/uploads/{id}", s.cancelUpload)
	private.HandleFunc("GET /api/copies", s.listCopies)
	private.HandleFunc("POST /api/copies", s.copyNow)
	private.HandleFunc("PUT /api/accounts/{account}/files/{file}/copy", s.keepCopy)
	private.HandleFunc("DELETE /api/accounts/{account}/files/{file}/copy", s.stopCopy)
	private.HandleFunc("POST /api/sync", s.sync)
	private.HandleFunc("POST /api/google/connect", s.startSignIn)
	private.HandleFunc("GET /api/google/callback", s.finishSignIn)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.Handle("/api/", s.loggedIn(private))
	mux.Handle("/", webApp(config.App))
	return secure(http.NewCrossOriginProtection().Handler(mux))
}

// webApp serves files, and index.html for addresses that belong to the app's
// own pages.
func webApp(app fs.FS) http.Handler {
	files := http.FileServerFS(app)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if strings.HasPrefix(name, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
			if _, err := fs.Stat(app, name); name != "" && err != nil {
				http.ServeFileFS(w, r, app, "index.html")
				return
			}
		}
		files.ServeHTTP(w, r)
	})
}

func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
