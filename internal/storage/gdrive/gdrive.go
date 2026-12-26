// Package gdrive stores files in one Google Drive account. It talks to the
// Drive v3 HTTP API directly.
package gdrive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"trove/internal/storage"
)

const (
	// DefaultBaseURL is Google's API; tests point at a fake instead.
	DefaultBaseURL = "https://www.googleapis.com"

	pieceSize  = 256 << 10
	folderMIME = "application/vnd.google-apps.folder"
	fileFields = "id,name,parents,mimeType,size,modifiedTime,sha256Checksum"
)

// TokenSource returns an access token, refreshing it when needed. A token that
// Google just refused is passed in, so it is not handed out again.
type TokenSource func(ctx context.Context, refused string) (string, error)

// Drive is one connected Google account.
type Drive struct {
	baseURL string
	client  *http.Client
	token   TokenSource
}

var _ storage.Adapter = (*Drive)(nil)

// New connects to the Drive API at baseURL.
func New(baseURL string, client *http.Client, token TokenSource) *Drive {
	return &Drive{baseURL: baseURL, client: client, token: token}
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
	query := url.Values{
		"q":        {"trashed = false and 'me' in owners"},
		"pageSize": {"1000"},
		"fields":   {"nextPageToken,files(" + fileFields + ")"},
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	var list struct {
		NextPageToken string     `json:"nextPageToken"`
		Files         []fileJSON `json:"files"`
	}
	if err := d.getJSON(ctx, "/drive/v3/files", query, &list); err != nil {
		return storage.Page{}, err
	}
	page := storage.Page{Next: list.NextPageToken, Files: make([]storage.File, len(list.Files))}
	for i, f := range list.Files {
		page.Files[i] = f.toFile()
	}
	return page, nil
}

// Open implements storage.Adapter.
func (d *Drive) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	resp, err := d.do(ctx, http.MethodGet, d.baseURL+"/drive/v3/files/"+url.PathEscape(id)+"?alt=media", nil, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer closeBody(resp)
		return nil, apiError(resp)
	}
	return resp.Body, nil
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
		file := f.toFile()
		return storage.Progress{Received: file.Size, File: &file}, nil
	case http.StatusNotFound, http.StatusGone:
		return storage.Progress{}, storage.ErrSessionExpired
	default:
		return storage.Progress{}, apiError(resp)
	}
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
}

func (f fileJSON) toFile() storage.File {
	file := storage.File{
		ID: f.ID, Name: f.Name, MIMEType: f.MIMEType, IsFolder: f.MIMEType == folderMIME,
		Size: f.Size, Modified: f.ModifiedTime, SHA256: f.SHA256Checksum,
	}
	if len(f.Parents) > 0 {
		file.ParentID = f.Parents[0]
	}
	return file
}

func (d *Drive) getJSON(ctx context.Context, path string, query url.Values, into any) error {
	resp, err := d.do(ctx, http.MethodGet, d.baseURL+path+"?"+query.Encode(), nil, nil)
	if err != nil {
		return err
	}
	defer closeBody(resp)
	if resp.StatusCode != http.StatusOK {
		return apiError(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return fmt.Errorf("gdrive: read %s: %w", path, err)
	}
	return nil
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
	case reason == "storageQuotaExceeded":
		return storage.ErrFull
	case resp.StatusCode == http.StatusTooManyRequests,
		reason == "rateLimitExceeded", reason == "userRateLimitExceeded":
		return storage.ErrRateLimited
	}
	return fmt.Errorf("gdrive: status %d %s: %s", resp.StatusCode, reason, body.Error.Message)
}

func closeBody(resp *http.Response) { _ = resp.Body.Close() }
