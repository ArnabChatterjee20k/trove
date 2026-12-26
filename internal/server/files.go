package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"trove/internal/catalog"
	"trove/internal/storage"
	"trove/internal/store"
)

type fileJSON struct {
	AccountID string    `json:"accountId"`
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	IsFolder  bool      `json:"isFolder"`
	Size      int64     `json:"size"`
	Modified  time.Time `json:"modified"`
	WebURL    string    `json:"webUrl,omitempty"`
	// HasPicture says that a thumbnail is likely; Google makes them with a delay.
	HasPicture bool `json:"hasPicture,omitempty"`
	// Preview is how the browser can show it: image, video, audio or page.
	Preview  string `json:"preview,omitempty"`
	Location string `json:"location,omitempty"` // only for search results
}

func toFileJSON(accountID string, f storage.File) fileJSON {
	return fileJSON{
		AccountID: accountID, ID: f.ID, Name: f.Name, IsFolder: f.IsFolder,
		Size: f.Size, Modified: f.Modified, WebURL: f.WebURL,
		HasPicture: hasPicture(f), Preview: previews[f.MIMEType].kind,
	}
}

func hasPicture(f storage.File) bool {
	return strings.HasPrefix(f.MIMEType, "image/") || strings.HasPrefix(f.MIMEType, "video/") ||
		f.MIMEType == "application/pdf" || f.WebURL != ""
}

// inOrder sorts folders first, then by name.
func inOrder(a, b fileJSON) int {
	if a.IsFolder != b.IsFolder {
		if a.IsFolder {
			return -1
		}
		return 1
	}
	return cmp.Or(
		strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
		strings.Compare(a.AccountID+a.ID, b.AccountID+b.ID),
	)
}

type crumbJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// listFiles answers with one folder, or with the top folders of every account
// together when no folder is given.
func (s *server) listFiles(w http.ResponseWriter, r *http.Request) {
	accountID, folderID := r.FormValue("account"), r.FormValue("folder")
	accountIDs, path := []string{accountID}, []crumbJSON{}
	var err error
	if folderID == "" {
		accountIDs, err = s.accountIDs(r.Context())
	} else {
		path, err = s.path(r.Context(), accountID, folderID)
	}
	if errors.Is(err, storage.ErrNotFound) {
		writeError(w, http.StatusNotFound, "This folder is gone. It may have been moved to the trash.")
		return
	}
	files := []fileJSON{}
	for _, id := range accountIDs {
		var found []storage.File
		if err == nil {
			found, err = s.Store.Folder(r.Context(), id, folderID)
		}
		for _, f := range found {
			files = append(files, toFileJSON(id, f))
		}
	}
	if err != nil {
		internalError(w, "list files", err)
		return
	}
	slices.SortFunc(files, inOrder)
	writeJSON(w, map[string]any{"path": path, "files": files})
}

// search finds files and folders by name in every account.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	const most = 200
	files := []fileJSON{}
	words := strings.Fields(r.FormValue("q"))
	if len(words) == 0 {
		writeJSON(w, map[string]any{"files": files, "more": false})
		return
	}
	found, err := s.Store.Search(r.Context(), words)
	if err != nil {
		internalError(w, "search", err)
		return
	}
	parents := make(map[string]string, len(found))
	matches := make([]fileJSON, len(found))
	for i, f := range found {
		matches[i] = toFileJSON(f.AccountID, f.File)
		parents[f.AccountID+"/"+f.ID] = f.ParentID
	}
	slices.SortFunc(matches, inOrder)
	more := false
	for _, f := range matches {
		path, err := s.path(r.Context(), f.AccountID, parents[f.AccountID+"/"+f.ID])
		if errors.Is(err, storage.ErrNotFound) {
			continue // its folder just went to the trash
		}
		if err != nil {
			internalError(w, "search", err)
			return
		}
		if more = len(files) == most; more {
			break
		}
		names := make([]string, len(path))
		for i, folder := range path {
			names[i] = folder.Name
		}
		f.Location = strings.Join(names, " / ")
		files = append(files, f)
	}
	writeJSON(w, map[string]any{"files": files, "more": more})
}

func (s *server) accountIDs(ctx context.Context) ([]string, error) {
	accounts, err := s.Store.Accounts(ctx)
	ids := make([]string, len(accounts))
	for i, a := range accounts {
		ids[i] = a.ID
	}
	return ids, err
}

// path returns the folders from the top down to this one.
func (s *server) path(ctx context.Context, accountID, folderID string) ([]crumbJSON, error) {
	const deepest = 200 // stops on a loop; Drive itself allows 100 levels
	var path []crumbJSON
	for id := folderID; id != ""; {
		folder, err := s.Store.File(ctx, accountID, id)
		if err != nil {
			return nil, err
		}
		if !folder.IsFolder || len(path) == deepest {
			return nil, storage.ErrNotFound
		}
		path = append(path, crumbJSON{folder.ID, folder.Name})
		id = folder.ParentID
	}
	slices.Reverse(path)
	return path, nil
}

// sync brings every account's file list up to date.
func (s *server) sync(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.Store.Accounts(r.Context())
	if err != nil {
		internalError(w, "read accounts", err)
		return
	}
	// A first list of a big account is slow. Finish it even if the page closes.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
	defer cancel()
	problems := make([]string, len(accounts))
	var wait sync.WaitGroup
	for i, a := range accounts {
		wait.Go(func() { problems[i] = s.syncAccount(ctx, a) })
	}
	wait.Wait()
	writeJSON(w, map[string]any{"problems": slices.DeleteFunc(problems, func(p string) bool { return p == "" })})
}

// syncAccount returns what went wrong, for the owner to read.
func (s *server) syncAccount(ctx context.Context, a store.ConnectedAccount) string {
	defer s.syncs.lock(a.ID)()

	adapter, err := s.adapter(a)
	if err == nil {
		err = catalog.Sync(ctx, s.Store, a.ID, adapter, s.Now())
	}
	switch {
	case err == nil:
		return ""
	case errors.Is(err, storage.ErrUnauthorized):
		return "Google signed " + a.Email + " out. Connect it again on the Accounts page."
	}
	log.Printf("sync account %s: %v", a.ID, err)
	return "Couldn't update the files of " + a.Email + ". This list may be out of date."
}

// download passes a file through without storing it.
func (s *server) download(w http.ResponseWriter, r *http.Request) {
	accountID, fileID := r.PathValue("account"), r.PathValue("file")
	file, err := s.Store.File(r.Context(), accountID, fileID)
	if err == nil && (file.IsFolder || file.WebURL != "") {
		writeError(w, http.StatusConflict, "This can't be downloaded as a file.")
		return
	}
	var content io.ReadCloser
	var size int64
	if err == nil {
		content, size, err = s.open(r.Context(), accountID, fileID)
	}
	if err != nil {
		openError(w, err)
		return
	}
	defer func() { _ = content.Close() }()

	sendDownload(w, r, file.Name, content, size)
}

func sendDownload(w http.ResponseWriter, r *http.Request, name string, content io.Reader, size int64) {
	// Always a download with a neutral type, so a stored web page can't run here.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if size >= 0 { // not the listed size, which can be older than the content
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.Header().Set("Cache-Control", "no-store")
	passOn(r.Context(), w, content, size)
}

func openError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "This file is gone. It may have been deleted.")
	case errors.Is(err, storage.ErrUnauthorized):
		writeError(w, http.StatusConflict, "Google signed this account out. Connect it again on the Accounts page.")
	case errors.Is(err, storage.ErrRefused):
		writeError(w, http.StatusConflict, "Google refuses to hand out this file, for example because it looks harmful. Try it at drive.google.com.")
	default:
		internalError(w, "open file", err)
	}
}

func passOn(ctx context.Context, w io.Writer, content io.Reader, size int64) {
	if n, err := io.Copy(w, content); err != nil {
		if ctx.Err() == nil { // otherwise the browser had enough, as when skipping in a video
			log.Printf("download stopped after %d of %d bytes: %v", n, size, err)
		}
		panic(http.ErrAbortHandler) // breaks the connection, so the browser reports a failed download
	}
}

// thumbnail passes a small picture through. Neither Trove nor the browser keeps it.
func (s *server) thumbnail(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), s.ThumbnailTime)
	defer cancel()
	adapter, err := s.adapterByID(ctx, r.PathValue("account"))
	var picture io.ReadCloser
	var mimeType string
	if err == nil {
		picture, mimeType, err = adapter.Thumbnail(ctx, r.PathValue("file"))
	}
	if err != nil {
		if !errors.Is(err, storage.ErrNotFound) && r.Context().Err() == nil {
			log.Printf("thumbnail: %v", err)
		}
		writeError(w, http.StatusNotFound, "This file has no picture.")
		return
	}
	defer func() { _ = picture.Close() }()
	// Only plain pictures: an SVG or a web page could run code here.
	if !slices.Contains([]string{"image/jpeg", "image/png", "image/webp", "image/gif"}, mimeType) {
		writeError(w, http.StatusNotFound, "This file has no picture.")
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.Copy(w, picture); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (s *server) open(ctx context.Context, accountID, fileID string) (io.ReadCloser, int64, error) {
	adapter, err := s.adapterByID(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	return adapter.Open(ctx, fileID)
}

func (s *server) adapterByID(ctx context.Context, accountID string) (storage.Adapter, error) {
	accounts, err := s.Store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(accounts, func(a store.ConnectedAccount) bool { return a.ID == accountID })
	if i < 0 {
		return nil, storage.ErrNotFound
	}
	return s.adapter(accounts[i])
}

// locks lets one request at a time work on the same thing.
type locks struct{ byID sync.Map }

// lock waits for its turn and returns how to end it.
func (l *locks) lock(id string) (unlock func()) {
	mu, _ := l.byID.LoadOrStore(id, new(sync.Mutex))
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}
