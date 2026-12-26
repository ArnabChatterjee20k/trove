// Package fakegoogle imitates the parts of the Google Drive API that
// Trove uses, in memory, so tests never need a real account.
package fakegoogle

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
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

const (
	pieceSize  = 256 << 10
	folderMIME = "application/vnd.google-apps.folder"
)

// Google is one fake account. Set the exported fields before the first request.
type Google struct {
	Limit    int64
	PageSize int
	Email    string

	id, accessToken, refreshToken string

	mu               sync.Mutex
	mux              *http.ServeMux
	files            []*file
	uploads          map[string]*upload
	nextID           int
	fail             *failure
	changes          []string
	reads            int
	oldestCursor     int
	cut              bool
	cutNext          string
	stallNext        string
	onFolder         func()
	refused, refusal string

	codes         map[string]signIn
	signedOut     bool
	accept        int  // how much of the next piece arrives before the connection drops; -1 is normal
	late          bool // the next piece arrives after the next question about it
	dropRename    bool
	dropMove      bool
	dropCreate    bool
	loseFolders   bool
	thumbnailLink string
	stall         bool
	corrupt       bool // changes the next byte that arrives
	expired       bool // the access token
	refreshes     int
}

type file struct {
	meta    metadata
	content []byte
	trashed bool
	old     []revision
}

// revision is an earlier content.
type revision struct {
	content  []byte
	modified time.Time
}

type metadata struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Parents        []string  `json:"parents,omitempty"`
	MIMEType       string    `json:"mimeType"`
	Size           string    `json:"size,omitempty"`
	ModifiedTime   time.Time `json:"modifiedTime"`
	SHA256Checksum string    `json:"sha256Checksum,omitempty"`
	WebViewLink    string    `json:"webViewLink,omitempty"`
	ThumbnailLink  string    `json:"thumbnailLink,omitempty"`
}

type listedFile struct {
	metadata
	ExplicitlyTrashed bool `json:"explicitlyTrashed"`
}

type changedFile struct {
	metadata
	Trashed   bool `json:"trashed"`
	OwnedByMe bool `json:"ownedByMe"`
}

type upload struct {
	meta    metadata
	total   int64
	content []byte
	late    []byte
	done    *file
}

type failure struct {
	times  int
	status int
	reason string
}

// New returns an empty account with 15 GB of space.
func New() *Google {
	g := &Google{Limit: 15 << 30, PageSize: 1000, Email: Email, id: "account-1", accessToken: Token, refreshToken: RefreshToken, uploads: map[string]*upload{}, codes: map[string]signIn{}, accept: -1, mux: http.NewServeMux()}
	g.mux.HandleFunc("GET /drive/v3/about", g.about)
	g.mux.HandleFunc("GET /drive/v3/files", g.list)
	g.mux.HandleFunc("GET /drive/v3/files/generateIds", g.generateIDs)
	g.mux.HandleFunc("GET /drive/v3/files/{id}", g.download)
	g.mux.HandleFunc("GET /drive/v3/files/{id}/revisions", g.listRevisions)
	g.mux.HandleFunc("GET /drive/v3/files/{id}/revisions/{revision}", g.downloadRevision)
	g.mux.HandleFunc("GET /thumbnails/{id}", g.thumbnail)
	g.mux.HandleFunc("POST /drive/v3/files", g.create)
	g.mux.HandleFunc("GET /drive/v3/changes/startPageToken", g.cursor)
	g.mux.HandleFunc("GET /drive/v3/changes", g.listChanges)
	g.mux.HandleFunc("PATCH /drive/v3/files/{id}", g.update)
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
	if g.signedOut || g.expired || r.Header.Get("Authorization") != "Bearer "+g.accessToken {
		writeError(w, http.StatusUnauthorized, "authError")
		return
	}
	if f := g.onFolder; f != nil && r.Method == http.MethodPost && r.URL.Path == "/drive/v3/files" {
		g.onFolder = nil
		g.mu.Unlock()
		f()
		g.mu.Lock()
	}
	if g.loseFolders && r.Method == http.MethodPost && r.URL.Path == "/drive/v3/files" {
		g.mux.ServeHTTP(httptest.NewRecorder(), r)
		panic(http.ErrAbortHandler)
	}
	if g.loseFolders && strings.HasPrefix(r.URL.Path, "/drive/v3/changes") {
		writeError(w, http.StatusServiceUnavailable, "backendError")
		return
	}
	if f := g.fail; f != nil {
		if f.times--; f.times == 0 {
			g.fail = nil
		}
		writeError(w, f.status, f.reason)
		return
	}
	g.mux.ServeHTTP(w, r)
}

// AddFile puts a file in the account as if it was already there.
func (g *Google) AddFile(name string, content []byte) string {
	return g.add(metadata{Name: name, MIMEType: "application/octet-stream"}, content)
}

// AddTyped stores a file of a given type in a folder.
func (g *Google) AddTyped(parent, name, mimeType string, content []byte) string {
	return g.add(metadata{Name: name, MIMEType: mimeType, Parents: parents(parent)}, content)
}

// AddPicture stores a PNG picture, which has a thumbnail.
func (g *Google) AddPicture(parent, name string, content []byte) string {
	return g.add(metadata{Name: name, MIMEType: "image/png", Parents: parents(parent)}, content)
}

func (f *file) revisions() []revision {
	return append(slices.Clone(f.old), revision{f.content, f.meta.ModifiedTime})
}

// listRevisions answers with two at a time, oldest first.
func (g *Google) listRevisions(w http.ResponseWriter, r *http.Request) {
	f := g.find(r.PathValue("id"))
	if f == nil {
		writeError(w, http.StatusNotFound, "notFound")
		return
	}
	all := f.revisions()
	start, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
	var answer struct {
		Next      string           `json:"nextPageToken,omitempty"`
		Revisions []map[string]any `json:"revisions"`
	}
	for i := start; i < min(start+2, len(all)); i++ {
		answer.Revisions = append(answer.Revisions, map[string]any{
			"id": fmt.Sprint("rev-", i), "modifiedTime": all[i].modified, "size": strconv.Itoa(len(all[i].content)), "keepForever": false,
		})
	}
	if start+2 < len(all) {
		answer.Next = strconv.Itoa(start + 2)
	}
	writeJSON(w, answer)
}

func (g *Google) downloadRevision(w http.ResponseWriter, r *http.Request) {
	f := g.find(r.PathValue("id"))
	if f != nil {
		for i, old := range f.revisions() {
			if r.PathValue("revision") == fmt.Sprint("rev-", i) {
				_, _ = w.Write(old.content)
				return
			}
		}
	}
	writeError(w, http.StatusNotFound, "notFound")
}

// StallThumbnails makes every thumbnail stop halfway without ending.
func (g *Google) StallThumbnails() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stall = true
}

// SetThumbnailLink replaces the address of every thumbnail.
func (g *Google) SetThumbnailLink(link string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.thumbnailLink = link
}

func (g *Google) thumbnail(w http.ResponseWriter, r *http.Request) {
	f := g.find(r.PathValue("id"))
	if f == nil {
		writeError(w, http.StatusNotFound, "notFound")
		return
	}
	w.Header().Set("Content-Type", f.meta.MIMEType)
	if g.stall {
		_, _ = w.Write(f.content[:1])
		_ = http.NewResponseController(w).Flush()
		g.mu.Unlock()
		defer g.mu.Lock()
		<-r.Context().Done()
		return
	}
	_, _ = w.Write(f.content)
}

// AddFolder makes a folder. An empty parent means the top folder.
func (g *Google) AddFolder(name, parent string) string {
	return g.add(metadata{Name: name, MIMEType: folderMIME, Parents: parents(parent)}, nil)
}

// AddDoc makes a Google Doc, which has no content to download.
func (g *Google) AddDoc(name, link string) string {
	return g.add(metadata{Name: name, MIMEType: "application/vnd.google-apps.document", WebViewLink: link}, nil)
}

// AddFileIn is AddFile for another folder.
func (g *Google) AddFileIn(parent, name string, content []byte) string {
	return g.add(metadata{Name: name, MIMEType: "application/octet-stream", Parents: parents(parent)}, content)
}

func parents(id string) []string {
	if id == "" {
		return nil
	}
	return []string{id}
}

func (g *Google) add(meta metadata, content []byte) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	meta.ModifiedTime = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	return g.store(meta, content).meta.ID
}

// Replace gives a file new content, as an edit on another device would.
func (g *Google) Replace(id string, content []byte) {
	g.change(id, func(f *file) {
		f.old = append(f.old, revision{f.content, f.meta.ModifiedTime})
		f.setContent(content)
		f.meta.ModifiedTime = f.meta.ModifiedTime.Add(time.Hour)
	})
}

// CutDownloads breaks the connection halfway through every download.
func (g *Google) CutDownloads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cut = true
}

// DropMove makes the next move happen, but loses the answer.
func (g *Google) DropMove() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dropMove = true
}

// CutNext drops the connection halfway through the next download of a file.
func (g *Google) CutNext(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cutNext = id
}

// StallNext makes the next download of a file stop halfway without ending.
func (g *Google) StallNext(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stallNext = id
}

// OnFolder calls f once, before the next folder is made.
func (g *Google) OnFolder(f func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onFolder = f
}

// FailOpen refuses downloads of the files with this name.
func (g *Google) FailOpen(name, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused, g.refusal = name, reason
}

// Delete removes a file for good, without a change that says so.
func (g *Google) Delete(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.files = slices.DeleteFunc(g.files, func(f *file) bool { return f.meta.ID == id })
}

// Rename changes a file's name.
func (g *Google) Rename(id, name string) { g.change(id, func(f *file) { f.meta.Name = name }) }

// Move puts a file in another folder.
func (g *Google) Move(id, parent string) {
	g.change(id, func(f *file) { f.meta.Parents = []string{parent} })
}

// Trash moves a file to the trash, or takes it out. Files inside a trashed
// folder are in the trash too, but only the folder is reported as changed.
func (g *Google) Trash(id string, trashed bool) { g.change(id, func(f *file) { f.trashed = trashed }) }

func (g *Google) change(id string, do func(*file)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	do(g.find(id))
	g.changes = append(g.changes, id)
}

// ForgetChanges makes every cursor handed out so far invalid.
func (g *Google) ForgetChanges() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.oldestCursor = len(g.changes) + 1
	g.changes = append(g.changes, "")
}

// Reads counts requests for files and changes.
func (g *Google) Reads() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads
}

func (g *Google) find(id string) *file {
	for _, f := range g.files {
		if f.meta.ID == id {
			return f
		}
	}
	return nil
}

func (g *Google) inTrash(f *file) bool {
	for ; f != nil; f = g.find(f.meta.Parents[0]) {
		if f.trashed {
			return true
		}
	}
	return false
}

// FailNext makes the next requests fail.
func (g *Google) FailNext(times, status int, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fail = &failure{times, status, reason}
}

// DropAfter breaks the connection when this much of the next piece has arrived.
func (g *Google) DropAfter(size int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accept = size
}

// DelayNext drops the connection, and lets the piece arrive only after Google
// was asked about it once.
func (g *Google) DelayNext() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.late = true
}

// DropRename renames the next file but loses the answer.
func (g *Google) DropRename() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dropRename = true
}

// DropCreate makes the next folder but loses the answer.
func (g *Google) DropCreate() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dropCreate = true
}

// LoseFolders starts or ends an outage in which new folders are made but no
// answer arrives, and changes can't be read.
func (g *Google) LoseFolders(on bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.loseFolders = on
}

// Name returns the name of a file.
func (g *Google) Name(id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, f := range g.files {
		if f.meta.ID == id {
			return f.meta.Name
		}
	}
	return ""
}

// IDs returns every file ever stored, oldest first.
func (g *Google) IDs() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	ids := make([]string, len(g.files))
	for i, f := range g.files {
		ids[i] = f.meta.ID
	}
	return ids
}

// InTrash reports whether a file is in the trash.
func (g *Google) InTrash(id string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.inTrash(g.find(id))
}

// CorruptNext damages the next piece on its way.
func (g *Google) CorruptNext() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.corrupt = true
}

// ExpireUploads forgets every unfinished upload.
func (g *Google) ExpireUploads() {
	g.mu.Lock()
	defer g.mu.Unlock()
	clear(g.uploads)
}

func (g *Google) about(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{
		"user": map[string]string{"permissionId": g.id, "emailAddress": g.Email},
		"storageQuota": map[string]string{
			"limit": strconv.FormatInt(g.Limit, 10),
			"usage": strconv.FormatInt(g.used(), 10),
		},
	})
}

func (g *Google) list(w http.ResponseWriter, r *http.Request) {
	g.reads++
	var files []*file
	for _, f := range g.files {
		if g.inTrash(f) == strings.Contains(r.URL.Query().Get("q"), "trashed = true") {
			files = append(files, f)
		}
	}
	start := 0
	if token := r.URL.Query().Get("pageToken"); token != "" {
		n, err := strconv.Atoi(token)
		if err != nil || n < 0 || n > len(files) {
			writeError(w, http.StatusBadRequest, "invalid")
			return
		}
		start = n
	}
	end := min(start+g.PageSize, len(files))
	page := struct {
		Next  string       `json:"nextPageToken,omitempty"`
		Files []listedFile `json:"files"`
	}{Files: []listedFile{}}
	for _, f := range files[start:end] {
		page.Files = append(page.Files, listedFile{f.meta, f.trashed})
	}
	if end < len(files) {
		page.Next = strconv.Itoa(end)
	}
	writeJSON(w, page)
}

func (g *Google) download(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "root" {
		writeJSON(w, metadata{ID: RootID})
		return
	}
	f := g.find(id)
	switch {
	case f == nil:
		writeError(w, http.StatusNotFound, "notFound")
	case r.URL.Query().Get("alt") == "media" && g.refused == f.meta.Name:
		writeError(w, http.StatusForbidden, g.refusal)
	case r.URL.Query().Get("alt") == "media":
		w.Header().Set("Content-Length", strconv.Itoa(len(f.content)))
		if g.stallNext == id {
			g.stallNext = ""
			_, _ = w.Write(f.content[:len(f.content)/2])
			_ = http.NewResponseController(w).Flush()
			g.mu.Unlock() // others go on meanwhile
			<-r.Context().Done()
			g.mu.Lock()
			return
		}
		if g.cut || g.cutNext == id {
			g.cutNext = ""
			_, _ = w.Write(f.content[:len(f.content)/2])
			panic(http.ErrAbortHandler)
		}
		w.Header().Del("Content-Length")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.content))
	default:
		meta := f.meta
		if strings.HasPrefix(meta.MIMEType, "image/") {
			meta.ThumbnailLink = cmp.Or(g.thumbnailLink, "http://"+r.Host+"/thumbnails/"+meta.ID)
		}
		if r.URL.Query().Get("fields") == "headRevisionId" {
			writeJSON(w, map[string]string{"headRevisionId": fmt.Sprint("rev-", len(f.old))})
			return
		}
		writeJSON(w, changedFile{meta, g.inTrash(f), true})
	}
}

func (g *Google) cursor(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]string{"startPageToken": strconv.Itoa(len(g.changes))})
}

func (g *Google) listChanges(w http.ResponseWriter, r *http.Request) {
	g.reads++
	start, err := strconv.Atoi(r.URL.Query().Get("pageToken"))
	if err != nil || start < g.oldestCursor || start > len(g.changes) {
		writeError(w, http.StatusGone, "gone")
		return
	}
	end := min(start+g.PageSize, len(g.changes))
	changes := []map[string]any{}
	for _, id := range g.changes[start:end] {
		if f := g.find(id); f != nil {
			changes = append(changes, map[string]any{
				"fileId": id, "removed": false, "file": changedFile{f.meta, g.inTrash(f), true},
			})
		}
	}
	answer := map[string]any{"changes": changes}
	if end < len(g.changes) {
		answer["nextPageToken"] = strconv.Itoa(end)
	} else {
		answer["newStartPageToken"] = strconv.Itoa(end)
	}
	writeJSON(w, answer)
}

func (g *Google) update(w http.ResponseWriter, r *http.Request) {
	f := g.find(r.PathValue("id"))
	if f == nil {
		writeError(w, http.StatusNotFound, "notFound")
		return
	}
	change := struct {
		Trashed      *bool      `json:"trashed"`
		Name         *string    `json:"name"`
		ModifiedTime *time.Time `json:"modifiedTime"`
	}{&f.trashed, &f.meta.Name, &f.meta.ModifiedTime}
	if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
		writeError(w, http.StatusBadRequest, "badRequest")
		return
	}
	if to := r.URL.Query().Get("addParents"); to != "" {
		if r.URL.Query().Get("removeParents") != f.meta.Parents[0] {
			writeError(w, http.StatusForbidden, "cannotAddParent") // a file has one parent
			return
		}
		f.meta.Parents = []string{to}
	}
	g.changes = append(g.changes, f.meta.ID)
	if g.dropRename || (g.dropMove && r.URL.Query().Get("addParents") != "") {
		g.dropRename, g.dropMove = false, false
		panic(http.ErrAbortHandler)
	}
	writeJSON(w, changedFile{f.meta, g.inTrash(f), true})
}

func (g *Google) generateIDs(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string][]string{"ids": {g.newID("file")}})
}

// create makes a file without content, such as a folder.
func (g *Google) create(w http.ResponseWriter, r *http.Request) {
	var meta metadata
	if json.NewDecoder(r.Body).Decode(&meta) != nil {
		writeError(w, http.StatusBadRequest, "badRequest")
		return
	}
	for _, f := range g.files {
		if f.meta.ID == meta.ID {
			writeError(w, http.StatusConflict, "fileIdInUse")
			return
		}
	}
	meta.ModifiedTime = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	f := g.store(meta, nil)
	if g.dropCreate {
		g.dropCreate = false
		panic(http.ErrAbortHandler)
	}
	writeJSON(w, changedFile{f.meta, false, true})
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
	defer func() {
		if len(piece) == 0 {
			u.content, u.late = append(u.content, u.late...), nil
		}
	}()
	dropped := false
	contentRange := r.Header.Get("Content-Range")
	if contentRange != fmt.Sprintf("bytes */%d", u.total) {
		start := int64(len(u.content))
		end := start + int64(len(piece))
		want := fmt.Sprintf("bytes %d-%d/%d", start, end-1, u.total)
		if contentRange != want || end > u.total || (end < u.total && len(piece)%pieceSize != 0) {
			writeError(w, http.StatusBadRequest, "badRequest")
			return
		}
		if g.corrupt && len(piece) > 0 {
			piece[0]++
			g.corrupt = false
		}
		if g.late {
			g.late, u.late = false, piece
			panic(http.ErrAbortHandler)
		}
		if g.accept >= 0 {
			piece = piece[:min(g.accept, len(piece))]
			g.accept = -1
			dropped = true
		}
		u.content = append(u.content, piece...)
	}
	if received := int64(len(u.content)); received == u.total && u.done == nil {
		u.done = g.store(u.meta, u.content)
	}
	if dropped {
		panic(http.ErrAbortHandler)
	}
	if received := int64(len(u.content)); received < u.total {
		if received > 0 {
			w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", received-1))
		}
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	writeJSON(w, u.done.meta)
}

func (g *Google) store(meta metadata, content []byte) *file {
	if meta.ID == "" {
		meta.ID = g.newID("file")
	}
	if len(meta.Parents) == 0 {
		meta.Parents = []string{RootID}
	}
	f := &file{meta: meta}
	f.setContent(content)
	g.files = append(g.files, f)
	g.changes = append(g.changes, meta.ID)
	return f
}

func (f *file) setContent(content []byte) {
	f.content = content
	if !strings.HasPrefix(f.meta.MIMEType, "application/vnd.google-apps.") {
		sum := sha256.Sum256(content)
		f.meta.Size = strconv.Itoa(len(content))
		f.meta.SHA256Checksum = hex.EncodeToString(sum[:])
	}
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
