// Package gdrive stores files in one Google Drive account. It talks to the
// Drive v3 HTTP API directly.
package gdrive

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"trove/internal/storage"
)

const (
	// DefaultBaseURL is Google's API; tests point at a fake instead.
	DefaultBaseURL = "https://www.googleapis.com"

	pieceSize  = 256 << 10
	maxRetries = 4
	folderMIME = "application/vnd.google-apps.folder"
	fileFields = "id,name,parents,mimeType,size,modifiedTime,sha256Checksum,webViewLink"
)

// TokenSource returns an access token, refreshing it when needed. A token that
// Google just refused is passed in, so it is not handed out again.
type TokenSource func(ctx context.Context, refused string) (string, error)

// Drive is one connected Google account.
type Drive struct {
	baseURL string
	client  *http.Client
	token   TokenSource
	// Wait pauses between attempts. Tests replace it.
	Wait func(ctx context.Context, d time.Duration) error

	rootMu sync.Mutex
	rootID string
}

var _ storage.Adapter = (*Drive)(nil)

// New connects to the Drive API at baseURL.
func New(baseURL string, client *http.Client, token TokenSource) *Drive {
	d := &Drive{baseURL: baseURL, token: token, Wait: Wait}
	guarded := *client
	guarded.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) == 10 || !d.isGoogle(r.URL) {
			return errors.New("redirected to an unexpected address")
		}
		return nil
	}
	d.client = &guarded
	return d
}

// PieceSize implements storage.Adapter.
func (d *Drive) PieceSize() int64 { return pieceSize }

// Space implements storage.Adapter.
func (d *Drive) Space(ctx context.Context) (storage.Space, error) {
	var about struct {
		StorageQuota struct {
			Limit int64 `json:"limit,string"`
			Usage int64 `json:"usage,string"`
		} `json:"storageQuota"`
	}
	err := d.getJSON(ctx, "/drive/v3/about", url.Values{"fields": {"storageQuota(limit,usage)"}}, &about)
	return storage.Space{Used: about.StorageQuota.Usage, Limit: about.StorageQuota.Limit}, err
}

// List implements storage.Adapter.
func (d *Drive) List(ctx context.Context, pageToken string) (storage.Page, error) {
	return d.list(ctx, false, pageToken)
}

// ListTrash implements storage.Adapter.
func (d *Drive) ListTrash(ctx context.Context, pageToken string) (storage.Page, error) {
	return d.list(ctx, true, pageToken)
}

func (d *Drive) list(ctx context.Context, trash bool, pageToken string) (storage.Page, error) {
	query := url.Values{
		"q":        {fmt.Sprintf("trashed = %v and 'me' in owners", trash)},
		"pageSize": {"1000"},
		"fields":   {"nextPageToken,files(explicitlyTrashed," + fileFields + ")"},
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var list struct {
		NextPageToken string `json:"nextPageToken"`
		Files         []struct {
			fileJSON
			ExplicitlyTrashed bool `json:"explicitlyTrashed"`
		} `json:"files"`
	}
	if err := d.getJSON(ctx, "/drive/v3/files", query, &list); err != nil {
		return storage.Page{}, err
	}
	root, err := d.root(ctx)
	if err != nil {
		return storage.Page{}, err
	}
	page := storage.Page{Next: list.NextPageToken}
	for _, f := range list.Files {
		if f.ExplicitlyTrashed == trash {
			page.Files = append(page.Files, f.toFile(root))
		}
	}
	return page, nil
}

// Cursor implements storage.Adapter.
func (d *Drive) Cursor(ctx context.Context) (string, error) {
	var answer struct {
		StartPageToken string `json:"startPageToken"`
	}
	err := d.getJSON(ctx, "/drive/v3/changes/startPageToken", nil, &answer)
	return answer.StartPageToken, err
}

// Changes implements storage.Adapter.
func (d *Drive) Changes(ctx context.Context, cursor string) (storage.Changes, error) {
	var answer struct {
		NextPageToken     string `json:"nextPageToken"`
		NewStartPageToken string `json:"newStartPageToken"`
		Changes           []struct {
			FileID  string `json:"fileId"`
			Removed bool   `json:"removed"`
			File    *struct {
				fileJSON
				Trashed   bool `json:"trashed"`
				OwnedByMe bool `json:"ownedByMe"`
			} `json:"file"`
		} `json:"changes"`
	}
	err := d.getJSON(ctx, "/drive/v3/changes", url.Values{
		"pageToken": {cursor},
		"pageSize":  {"1000"},
		"fields":    {"nextPageToken,newStartPageToken,changes(fileId,removed,file(trashed,ownedByMe," + fileFields + "))"},
	}, &answer)
	if errors.Is(err, storage.ErrNotFound) || isStatus(err, http.StatusGone) || isStatus(err, http.StatusBadRequest) {
		return storage.Changes{}, storage.ErrCursorExpired
	}
	if err != nil {
		return storage.Changes{}, err
	}
	root, err := d.root(ctx)
	if err != nil {
		return storage.Changes{}, err
	}
	changes := storage.Changes{Cursor: answer.NewStartPageToken}
	if answer.NextPageToken != "" {
		changes.Cursor, changes.More = answer.NextPageToken, true
	}
	if changes.Cursor == "" {
		return storage.Changes{}, errors.New("gdrive: changes came without a next cursor")
	}
	for _, c := range answer.Changes {
		switch {
		case c.FileID == "" || c.FileID == root: // a shared drive, or the top folder itself
		case c.Removed || c.File == nil || c.File.Trashed || !c.File.OwnedByMe:
			changes.Removed = append(changes.Removed, c.FileID)
		default:
			changes.Changed = append(changes.Changed, c.File.toFile(root))
		}
	}
	return changes, nil
}

// root returns the ID of the top folder, which Drive gives as a parent.
func (d *Drive) root(ctx context.Context) (string, error) {
	d.rootMu.Lock()
	defer d.rootMu.Unlock()
	if d.rootID == "" {
		var f fileJSON
		if err := d.getJSON(ctx, "/drive/v3/files/root", url.Values{"fields": {"id"}}, &f); err != nil {
			return "", err
		}
		d.rootID = f.ID
	}
	return d.rootID, nil
}

// Stat implements storage.Adapter.
func (d *Drive) Stat(ctx context.Context, id string) (storage.File, error) {
	resp, err := d.get(ctx, filePath(id))
	if err != nil {
		return storage.File{}, err
	}
	return d.readFile(ctx, resp)
}

// Rename implements storage.Adapter.
func (d *Drive) Rename(ctx context.Context, id, name string, modified time.Time) (storage.File, error) {
	return d.change(ctx, id, nil, nameAndTime(name, modified))
}

func nameAndTime(name string, modified time.Time) map[string]any {
	return map[string]any{"name": name, "modifiedTime": modified.UTC().Format(time.RFC3339Nano)}
}

// Move implements storage.Adapter.
func (d *Drive) Move(ctx context.Context, id, parentID string) (storage.File, error) {
	now, err := d.Stat(ctx, id)
	if err != nil || now.ParentID == parentID {
		return now, err
	}
	return d.move(ctx, now, parentID, map[string]any{})
}

// MoveAs implements storage.Adapter.
func (d *Drive) MoveAs(ctx context.Context, id, parentID, name string, modified time.Time) (storage.File, error) {
	now, err := d.Stat(ctx, id)
	if err != nil {
		return storage.File{}, err
	}
	if now.ParentID == parentID {
		return d.Rename(ctx, id, name, modified)
	}
	return d.move(ctx, now, parentID, nameAndTime(name, modified))
}

func (d *Drive) move(ctx context.Context, now storage.File, parentID string, change map[string]any) (storage.File, error) {
	root, err := d.root(ctx)
	if err != nil {
		return storage.File{}, err
	}
	return d.change(ctx, now.ID, url.Values{
		"addParents": {cmp.Or(parentID, root)}, "removeParents": {cmp.Or(now.ParentID, root)},
	}, change)
}

// Restore implements storage.Adapter.
func (d *Drive) Restore(ctx context.Context, id string) (storage.File, error) {
	return d.change(ctx, id, nil, map[string]any{"trashed": false})
}

// change updates a file and returns it as it is then.
func (d *Drive) change(ctx context.Context, id string, query url.Values, change map[string]any) (storage.File, error) {
	resp, err := d.patch(ctx, id, query, change)
	if err != nil {
		return storage.File{}, err
	}
	return d.readFile(ctx, resp)
}

// CreateFolder implements storage.Adapter. It gets the ID first, so that asking
// again after a lost answer can't make a second folder.
func (d *Drive) CreateFolder(ctx context.Context, name, parentID string) (storage.File, error) {
	var ids struct {
		IDs []string `json:"ids"`
	}
	if err := d.getJSON(ctx, "/drive/v3/files/generateIds", url.Values{"count": {"1"}, "space": {"drive"}}, &ids); err != nil {
		return storage.File{}, err
	}
	if len(ids.IDs) != 1 {
		return storage.File{}, errors.New("gdrive: got no ID for a new folder")
	}
	meta := map[string]any{"id": ids.IDs[0], "name": name, "mimeType": folderMIME}
	if parentID != "" {
		meta["parents"] = []string{parentID}
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return storage.File{}, err
	}
	for attempt := 0; ; attempt++ {
		resp, err := d.do(ctx, http.MethodPost, d.baseURL+"/drive/v3/files?"+readFields, body, jsonBody)
		retry := err != nil && !errors.Is(err, storage.ErrUnauthorized)
		if err == nil {
			switch resp.StatusCode {
			case http.StatusOK:
				return d.readFile(ctx, resp)
			case http.StatusConflict: // an earlier attempt worked
				closeBody(resp)
				return d.Stat(ctx, ids.IDs[0])
			}
			err = apiError(resp)
			closeBody(resp)
			retry = isBusy(resp, err)
		}
		if !retry || attempt == maxRetries {
			return storage.File{}, err
		}
		if err := d.backOff(ctx, attempt); err != nil {
			return storage.File{}, err
		}
	}
}

// readFields asks for what readFile needs.
var readFields = url.Values{"fields": {"trashed," + fileFields}}.Encode()

var jsonBody = http.Header{"Content-Type": {"application/json; charset=UTF-8"}}

func filePath(id string) string { return "/drive/v3/files/" + url.PathEscape(id) + "?" + readFields }

// readFile reads the answer to a request for filePath.
func (d *Drive) readFile(ctx context.Context, resp *http.Response) (storage.File, error) {
	defer closeBody(resp)
	var f struct {
		fileJSON
		Trashed bool `json:"trashed"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
		return storage.File{}, fmt.Errorf("gdrive: read file: %w", err)
	}
	if f.Trashed {
		return storage.File{}, storage.ErrNotFound
	}
	root, err := d.root(ctx)
	return f.toFile(root), err
}

func (d *Drive) patch(ctx context.Context, id string, query url.Values, change map[string]any) (*http.Response, error) {
	body, err := json.Marshal(change)
	if err != nil {
		return nil, err
	}
	resp, err := d.do(ctx, http.MethodPatch, d.baseURL+filePath(id)+"&"+query.Encode(), body, jsonBody)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer closeBody(resp)
		return nil, apiError(resp)
	}
	return resp, nil
}

// Open implements storage.Adapter.
func (d *Drive) Open(ctx context.Context, id string) (io.ReadCloser, int64, error) {
	resp, err := d.get(ctx, "/drive/v3/files/"+url.PathEscape(id)+"?alt=media")
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// OpenPart implements storage.Adapter.
func (d *Drive) OpenPart(ctx context.Context, id string, offset, length int64) (io.ReadCloser, int64, error) {
	part := fmt.Sprintf("bytes=%d-", offset)
	if length >= 0 {
		part += strconv.FormatInt(offset+length-1, 10)
	}
	resp, err := d.getWith(ctx, "/drive/v3/files/"+url.PathEscape(id)+"?alt=media", http.Header{"Range": {part}})
	if isStatus(err, http.StatusRequestedRangeNotSatisfiable) {
		return nil, 0, storage.ErrBadPart
	}
	if err != nil {
		return nil, 0, err
	}
	var start, end, total int64
	_, err = fmt.Sscanf(resp.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &total)
	if err != nil || resp.StatusCode != http.StatusPartialContent || start != offset {
		closeBody(resp)
		return nil, 0, errors.New("gdrive: got a different part than asked for")
	}
	return resp.Body, total, nil
}

// Versions implements storage.Adapter. Google deletes a version 30 days after
// newer content arrived, unless it is marked to be kept.
func (d *Drive) Versions(ctx context.Context, id string) ([]storage.Version, error) {
	var versions []storage.Version
	query := url.Values{"pageSize": {"1000"}, "fields": {"nextPageToken,revisions(id,modifiedTime,size,keepForever)"}}
	for {
		var page struct {
			NextPageToken string `json:"nextPageToken"`
			Revisions     []struct {
				ID           string    `json:"id"`
				ModifiedTime time.Time `json:"modifiedTime"`
				Size         int64     `json:"size,string"`
				KeepForever  bool      `json:"keepForever"`
			} `json:"revisions"`
		}
		if err := d.getJSON(ctx, "/drive/v3/files/"+url.PathEscape(id)+"/revisions", query, &page); err != nil {
			return nil, err
		}
		for _, r := range page.Revisions {
			versions = append(versions, storage.Version{ID: r.ID, Modified: r.ModifiedTime, Size: r.Size, Kept: r.KeepForever})
		}
		if page.NextPageToken == "" {
			break
		}
		query.Set("pageToken", page.NextPageToken)
	}
	var file struct {
		HeadRevisionID string `json:"headRevisionId"`
	}
	if err := d.getJSON(ctx, "/drive/v3/files/"+url.PathEscape(id), url.Values{"fields": {"headRevisionId"}}, &file); err != nil {
		return nil, err
	}
	// Google's documentation promises no order.
	isHead := func(v storage.Version) int {
		if v.ID == file.HeadRevisionID {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(versions, func(a, b storage.Version) int {
		return cmp.Or(isHead(a)-isHead(b), b.Modified.Compare(a.Modified))
	})
	if len(versions) > 0 && isHead(versions[0]) == 0 {
		versions[0].Kept = true // the current content is never deleted
	}
	return versions, nil
}

// OpenVersion implements storage.Adapter.
func (d *Drive) OpenVersion(ctx context.Context, id, version string) (io.ReadCloser, int64, error) {
	resp, err := d.get(ctx, "/drive/v3/files/"+url.PathEscape(id)+"/revisions/"+url.PathEscape(version)+"?alt=media")
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

// Thumbnail implements storage.Adapter.
func (d *Drive) Thumbnail(ctx context.Context, id string) (io.ReadCloser, string, error) {
	var f struct {
		ThumbnailLink string `json:"thumbnailLink"`
	}
	err := d.getJSON(ctx, "/drive/v3/files/"+url.PathEscape(id), url.Values{"fields": {"thumbnailLink"}}, &f)
	if err != nil {
		return nil, "", err
	}
	if f.ThumbnailLink == "" {
		return nil, "", storage.ErrNotFound
	}
	if link, err := url.Parse(f.ThumbnailLink); err != nil || !d.isGoogle(link) {
		return nil, "", errors.New("gdrive: thumbnail at an unexpected address")
	}
	resp, err := d.do(ctx, http.MethodGet, f.ThumbnailLink, nil, nil)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		defer closeBody(resp)
		return nil, "", apiError(resp)
	}
	return resp.Body, resp.Header.Get("Content-Type"), nil
}

var googleHost = regexp.MustCompile(`^([a-z0-9-]+\.)+(googleapis|googleusercontent|google)\.com$`)

// isGoogle guards the access token: it opens the whole account.
func (d *Drive) isGoogle(u *url.URL) bool {
	return u.Scheme == "https" && googleHost.MatchString(u.Host) ||
		d.baseURL != DefaultBaseURL && u.Scheme+"://"+u.Host == d.baseURL // the fake one
}

// Trash implements storage.Adapter.
func (d *Drive) Trash(ctx context.Context, id string) error {
	resp, err := d.patch(ctx, id, nil, map[string]any{"trashed": true})
	if err == nil {
		closeBody(resp)
	}
	return err
}

// StartUpload implements storage.Adapter. The session is a secret URL: anyone
// who has it can write to the upload, so it never leaves the server.
func (d *Drive) StartUpload(ctx context.Context, f storage.NewFile) (string, error) {
	meta := map[string]any{
		"name":         f.Name,
		"mimeType":     f.MIMEType,
		"modifiedTime": f.Modified.UTC().Format(time.RFC3339Nano),
	}
	if f.ParentID != "" {
		meta["parents"] = []string{f.ParentID}
	}
	body, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	resp, err := d.do(ctx, http.MethodPost,
		d.baseURL+"/upload/drive/v3/files?uploadType=resumable&fields="+url.QueryEscape(fileFields), body,
		http.Header{
			"Content-Type":            {"application/json; charset=UTF-8"},
			"X-Upload-Content-Type":   {f.MIMEType},
			"X-Upload-Content-Length": {strconv.FormatInt(f.Size, 10)},
		})
	if err != nil {
		return "", err
	}
	defer closeBody(resp)
	if resp.StatusCode != http.StatusOK {
		return "", apiError(resp)
	}
	session := resp.Header.Get("Location")
	if session == "" {
		return "", errors.New("gdrive: upload started without a session")
	}
	return session, nil
}

// UploadPiece implements storage.Adapter.
func (d *Drive) UploadPiece(ctx context.Context, session string, offset, total int64, piece []byte) (storage.Progress, error) {
	end := offset + int64(len(piece))
	isLast := end == total
	if offset < 0 || end > total || (!isLast && (len(piece) == 0 || len(piece)%pieceSize != 0)) {
		return storage.Progress{}, storage.ErrBadPiece
	}
	if len(piece) == 0 {
		return d.UploadProgress(ctx, session, total)
	}
	return d.putPiece(ctx, session, fmt.Sprintf("bytes %d-%d/%d", offset, end-1, total), piece)
}

// UploadProgress implements storage.Adapter.
func (d *Drive) UploadProgress(ctx context.Context, session string, total int64) (storage.Progress, error) {
	return d.putPiece(ctx, session, fmt.Sprintf("bytes */%d", total), nil)
}

func (d *Drive) putPiece(ctx context.Context, session, contentRange string, piece []byte) (storage.Progress, error) {
	resp, err := d.do(ctx, http.MethodPut, session, piece, http.Header{"Content-Range": {contentRange}})
	if err != nil {
		return storage.Progress{}, err
	}
	defer closeBody(resp)
	switch resp.StatusCode {
	case http.StatusPermanentRedirect: // Google's "send more"
		received, err := receivedBytes(resp.Header.Get("Range"))
		return storage.Progress{Received: received}, err
	case http.StatusOK, http.StatusCreated:
		var f fileJSON
		if err := json.NewDecoder(resp.Body).Decode(&f); err != nil {
			return storage.Progress{}, fmt.Errorf("gdrive: read uploaded file: %w", err)
		}
		root, err := d.root(ctx)
		if err != nil {
			return storage.Progress{}, err
		}
		file := f.toFile(root)
		return storage.Progress{Received: file.Size, File: &file}, nil
	}
	err = apiError(resp)
	// A session that is refused stays refused, unless the reason is known.
	if e := (statusError{}); errors.Is(err, storage.ErrNotFound) || (errors.As(err, &e) && e.status < 500) {
		return storage.Progress{}, storage.ErrSessionExpired
	}
	return storage.Progress{}, err
}

// receivedBytes reads a header like "bytes=0-524287". No header means nothing arrived.
func receivedBytes(header string) (int64, error) {
	if header == "" {
		return 0, nil
	}
	last, ok := strings.CutPrefix(header, "bytes=0-")
	n, err := strconv.ParseInt(last, 10, 64)
	if !ok || err != nil || n < 0 {
		return 0, fmt.Errorf("gdrive: unexpected Range header %q", header)
	}
	return n + 1, nil
}

type fileJSON struct {
	ID             string    `json:"id"`
	Name           string    `json:"name"`
	Parents        []string  `json:"parents"`
	MIMEType       string    `json:"mimeType"`
	Size           int64     `json:"size,string"`
	ModifiedTime   time.Time `json:"modifiedTime"`
	SHA256Checksum string    `json:"sha256Checksum"`
	WebViewLink    string    `json:"webViewLink"`
}

func (f fileJSON) toFile(root string) storage.File {
	file := storage.File{
		ID: f.ID, Name: f.Name, MIMEType: f.MIMEType, IsFolder: f.MIMEType == folderMIME,
		Size: f.Size, Modified: f.ModifiedTime, SHA256: f.SHA256Checksum,
	}
	if len(f.Parents) > 0 && f.Parents[0] != root {
		file.ParentID = f.Parents[0]
	}
	if strings.HasPrefix(f.MIMEType, "application/vnd.google-apps.") && !file.IsFolder {
		file.WebURL = f.WebViewLink
	}
	return file
}

func (d *Drive) getJSON(ctx context.Context, path string, query url.Values, into any) error {
	resp, err := d.get(ctx, path+"?"+query.Encode())
	if err != nil {
		return err
	}
	defer closeBody(resp)
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return fmt.Errorf("gdrive: read %s: %w", path, err)
	}
	return nil
}

// get reads from Drive, trying again when Google is busy or has a fault.
func (d *Drive) get(ctx context.Context, path string) (*http.Response, error) {
	return d.getWith(ctx, path, nil)
}

func (d *Drive) getWith(ctx context.Context, path string, header http.Header) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		resp, err := d.do(ctx, http.MethodGet, d.baseURL+path, nil, header)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
			return resp, nil
		}
		err = apiError(resp)
		closeBody(resp)
		if attempt == maxRetries || !isBusy(resp, err) {
			return nil, err
		}
		if err := d.backOff(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

// isBusy reports whether Google may answer differently in a moment.
func isBusy(resp *http.Response, err error) bool {
	return resp.StatusCode >= 500 || errors.Is(err, storage.ErrRateLimited)
}

// backOff waits 1, 2, 4 and then 8 seconds, plus up to 1 so accounts don't retry
// together.
func (d *Drive) backOff(ctx context.Context, attempt int) error {
	return d.Wait(ctx, time.Second<<attempt+rand.N(time.Second))
}

// Wait pauses, but not longer than ctx lasts.
func Wait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// do sends a request. Google can refuse a token that looks valid here, for
// example after the computer slept, so that gets one more try.
func (d *Drive) do(ctx context.Context, method, target string, body []byte, header http.Header) (*http.Response, error) {
	token, err := d.token(ctx, "")
	if err != nil {
		return nil, err
	}
	resp, err := d.send(ctx, token, method, target, body, header)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	closeBody(resp)
	if token, err = d.token(ctx, token); err != nil {
		return nil, err
	}
	return d.send(ctx, token, method, target, body, header)
}

func (d *Drive) send(ctx context.Context, token, method, target string, body []byte, header http.Header) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("gdrive: invalid request address")
	}
	if header != nil {
		req.Header = header.Clone()
	}
	req.Header.Set("Accept-Encoding", "identity") // compressed answers have no size
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := d.client.Do(req)
	if err != nil {
		// url.Error contains the full address, which can be a secret session.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("gdrive: %s: %w", method, err)
	}
	return resp, nil
}

func apiError(resp *http.Response) error {
	var body struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	// A body that is not JSON still leaves a useful status code.
	_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body)
	reason := ""
	if len(body.Error.Errors) > 0 {
		reason = body.Error.Errors[0].Reason
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return storage.ErrUnauthorized
	case resp.StatusCode == http.StatusNotFound:
		return storage.ErrNotFound
	case strings.HasPrefix(reason, "cannotDownload"): // such as cannotDownloadAbusiveFile
		return storage.ErrRefused
	case reason == "storageQuotaExceeded":
		return storage.ErrFull
	case resp.StatusCode == http.StatusTooManyRequests,
		reason == "rateLimitExceeded", reason == "userRateLimitExceeded":
		return storage.ErrRateLimited
	}
	return statusError{resp.StatusCode, reason, body.Error.Message}
}

type statusError struct {
	status          int
	reason, message string
}

func (e statusError) Error() string {
	return fmt.Sprintf("gdrive: status %d %s: %s", e.status, e.reason, e.message)
}

func isStatus(err error, status int) bool {
	var e statusError
	return errors.As(err, &e) && e.status == status
}

func closeBody(resp *http.Response) { _ = resp.Body.Close() }
