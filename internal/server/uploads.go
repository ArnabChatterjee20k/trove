package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

const (
	// pieceBytes is what the browser sends at a time. Together with maxPieces
	// it limits the memory uploads can use to 64 MB.
	pieceBytes = 8 << 20
	maxPieces  = 8

	// uploadTime stays below the week after which Google forgets an upload.
	uploadTime = 6 * 24 * time.Hour
)

var (
	errRestart  = errors.New("upload must start again")
	errDamaged  = errors.New("the copy in Google is different from the file")
	errNoSpace  = errors.New("no account has enough space")
	errPosition = errors.New("piece does not fit")
)

type progressJSON struct {
	ID        string `json:"id,omitempty"`
	Received  int64  `json:"received"`
	Done      bool   `json:"done"`
	Unchanged bool   `json:"unchanged,omitempty"` // it was already there
	PieceSize int64  `json:"pieceSize,omitempty"`
}

// startUpload begins an upload, or continues one of the same file.
func (s *server) startUpload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID string `json:"accountId"` // empty: the one with the most space
		FolderID  string `json:"folderId"`  // empty: the top folder
		Name      string `json:"name"`
		Type      string `json:"type"`
		Size      int64  `json:"size"`
		Modified  int64  `json:"modified"` // milliseconds
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil ||
		body.Name == "" || body.Size < 0 || (body.FolderID != "" && body.AccountID == "") {
		writeError(w, http.StatusBadRequest, "This upload is missing something.")
		return
	}
	u := store.Upload{
		AccountID: body.AccountID, FolderID: body.FolderID, Name: body.Name,
		Size: body.Size, Modified: time.UnixMilli(body.Modified),
	}
	progress, err := s.beginUpload(r.Context(), u, cmp.Or(body.Type, "application/octet-stream"))
	if err != nil {
		uploadError(w, "start upload", err)
		return
	}
	progress.PieceSize = pieceBytes
	writeJSON(w, progress)
}

func (s *server) beginUpload(ctx context.Context, u store.Upload, mimeType string) (progressJSON, error) {
	if u.FolderID != "" {
		if folder, err := s.Store.File(ctx, u.AccountID, u.FolderID); err != nil || !folder.IsFolder {
			return progressJSON{}, cmp.Or(err, storage.ErrNotFound)
		}
	}
	unchanged, err := s.Store.HasFile(ctx, u)
	if err != nil || unchanged {
		return progressJSON{Received: u.Size, Done: true, Unchanged: true}, err
	}
	earlier, err := s.Store.FindUpload(ctx, u)
	if err == nil {
		progress, err := s.askProgress(ctx, earlier.ID)
		if !errors.Is(err, errRestart) && !errors.Is(err, storage.ErrNotFound) {
			return progress, err
		}
	} else if !errors.Is(err, storage.ErrNotFound) {
		return progressJSON{}, err
	}

	if u.AccountID == "" {
		if u.AccountID, err = s.roomiest(ctx, u.Size); err != nil {
			return progressJSON{}, err
		}
	}
	adapter, err := s.adapterByID(ctx, u.AccountID)
	if err != nil {
		return progressJSON{}, err
	}
	u.ID = rand.Text()
	u.Session, err = adapter.StartUpload(ctx, storage.NewFile{
		Name: u.Name, ParentID: u.FolderID, MIMEType: mimeType, Size: u.Size, Modified: u.Modified,
	})
	if err != nil {
		return progressJSON{}, err
	}
	if u.Hashes, err = hashSteps(nil, nil, adapter.PieceSize()); err != nil {
		return progressJSON{}, err
	}
	now := s.Now()
	return progressJSON{ID: u.ID}, s.Store.AddUpload(ctx, u, now, now.Add(-uploadTime))
}

// roomiest returns the account with the most free space.
func (s *server) roomiest(ctx context.Context, size int64) (string, error) {
	accounts, err := s.Store.Accounts(ctx)
	if err != nil {
		return "", err
	}
	free, errs := make([]int64, len(accounts)), make([]error, len(accounts))
	var wait sync.WaitGroup
	for i, a := range accounts {
		wait.Go(func() {
			var space storage.Space
			space, errs[i] = s.space(ctx, a)
			free[i] = space.Limit - space.Used
			if space.Limit == 0 {
				free[i] = 1 << 62
			}
		})
	}
	wait.Wait()
	best := -1
	for i := range accounts {
		if errs[i] == nil && free[i] >= size && (best < 0 || free[i] > free[best]) {
			best = i
		}
	}
	if best < 0 {
		// An account that can't be read is a better explanation than "full".
		return "", cmp.Or(errors.Join(errs...), errNoSpace)
	}
	return accounts[best].ID, nil
}

func (s *server) uploadProgress(w http.ResponseWriter, r *http.Request) {
	progress, err := s.askProgress(r.Context(), r.PathValue("id"))
	if err != nil {
		uploadError(w, "read upload progress", err)
		return
	}
	writeJSON(w, progress)
}

// askProgress asks the storage, because an answer to us can get lost.
func (s *server) askProgress(ctx context.Context, id string) (progressJSON, error) {
	defer s.uploads.lock(id)()
	u, adapter, err := s.upload(ctx, id)
	if err != nil {
		return progressJSON{}, err
	}
	progress, err := adapter.UploadProgress(ctx, u.Session, u.Size)
	return s.settle(ctx, adapter, u, progress, err)
}

func (s *server) uploadPiece(w http.ResponseWriter, r *http.Request) {
	offset, err := strconv.ParseInt(r.FormValue("offset"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "This piece has no position.")
		return
	}
	select {
	case s.pieces <- struct{}{}:
		defer func() { <-s.pieces }()
	case <-r.Context().Done():
		return
	}
	piece, err := io.ReadAll(http.MaxBytesReader(w, r.Body, pieceBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "This piece did not arrive completely.")
		return
	}
	progress, err := s.passOn(r.Context(), r.PathValue("id"), offset, piece)
	if err != nil {
		uploadError(w, "upload piece", err)
		return
	}
	writeJSON(w, progress)
}

func (s *server) passOn(ctx context.Context, id string, offset int64, piece []byte) (progressJSON, error) {
	defer s.uploads.lock(id)()
	u, adapter, err := s.upload(ctx, id)
	if err != nil {
		return progressJSON{}, err
	}
	if offset != u.Received { // sent twice, or from two tabs: say where we are
		return progressJSON{ID: u.ID, Received: u.Received}, nil
	}
	step, end := adapter.PieceSize(), offset+int64(len(piece))
	if end > u.Size || (end < u.Size && (len(piece) == 0 || int64(len(piece))%step != 0)) {
		return progressJSON{}, errPosition
	}
	// Saved before sending: if the answer gets lost, the checksum is still
	// known for whatever part has arrived.
	start, err := hashAt(u, offset, step)
	if err != nil {
		return progressJSON{}, err
	}
	u.HashedFrom = offset
	if u.Hashes, err = hashSteps(start, piece, step); err != nil {
		return progressJSON{}, err
	}
	if err := s.Store.SaveProgress(ctx, u); err != nil {
		return progressJSON{}, err
	}
	progress, err := adapter.UploadPiece(ctx, u.Session, offset, u.Size, piece)
	return s.settle(ctx, adapter, u, progress, err)
}

// settle records what the storage answered and finishes the upload when complete.
func (s *server) settle(ctx context.Context, adapter storage.Adapter, u store.Upload, p storage.Progress, err error) (progressJSON, error) {
	// The storage has already acted, so record it even if the browser is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if errors.Is(err, storage.ErrSessionExpired) {
		return progressJSON{}, cmp.Or(s.Store.RemoveUpload(ctx, u.ID), errRestart)
	}
	if err != nil {
		return progressJSON{}, err
	}
	state, err := hashAt(u, p.Received, adapter.PieceSize())
	if p.File == nil {
		if err != nil {
			return progressJSON{}, cmp.Or(s.Store.RemoveUpload(ctx, u.ID), err)
		}
		u.Received = p.Received
		return progressJSON{ID: u.ID, Received: u.Received}, s.Store.SaveProgress(ctx, u)
	}
	var sum string
	if err == nil {
		sum, err = finishHash(state)
	}
	// A checksum that is missing says nothing about the copy, so it is not
	// treated as damage; the size still has to match.
	if err != nil || p.File.Size != u.Size || (p.File.SHA256 != "" && p.File.SHA256 != sum) {
		log.Printf("upload %s: sent %d bytes with checksum %q (%v), stored %d with %q",
			u.ID, u.Size, sum, err, p.File.Size, p.File.SHA256)
		// Forget it only once the bad copy is gone, so asking again tries again.
		if err := adapter.Trash(ctx, p.File.ID); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return progressJSON{}, err
		}
		return progressJSON{}, cmp.Or(s.Store.RemoveUpload(ctx, u.ID), errDamaged)
	}
	if p.File.SHA256 == "" {
		log.Printf("upload %s: stored without a checksum, compared the size only", u.ID)
	}
	return progressJSON{ID: u.ID, Received: u.Size, Done: true}, s.Store.FinishUpload(ctx, u, *p.File)
}

func (s *server) cancelUpload(w http.ResponseWriter, r *http.Request) {
	defer s.uploads.lock(r.PathValue("id"))()
	if err := s.Store.RemoveUpload(r.Context(), r.PathValue("id")); err != nil {
		internalError(w, "cancel upload", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) upload(ctx context.Context, id string) (store.Upload, storage.Adapter, error) {
	u, err := s.Store.Upload(ctx, id)
	if errors.Is(err, storage.ErrNotFound) {
		err = errRestart
	}
	if err != nil {
		return u, nil, err
	}
	adapter, err := s.adapterByID(ctx, u.AccountID)
	return u, adapter, err
}

// uploadError answers with a status the browser acts on: 503 means try this
// piece again, 410 means start the file again, anything else is final.
func uploadError(w http.ResponseWriter, action string, err error) {
	switch {
	case errors.Is(err, errRestart):
		writeError(w, http.StatusGone, "This upload has to start again.")
	case errors.Is(err, errDamaged):
		writeError(w, http.StatusBadGateway, "The copy in Google was damaged, so it was moved to the trash. Upload the file again.")
	case errors.Is(err, errPosition):
		writeError(w, http.StatusBadRequest, "This piece has the wrong size.")
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "This account or folder is gone.")
	case errors.Is(err, storage.ErrUnauthorized):
		writeError(w, http.StatusConflict, "Google signed this account out. Connect it again on the Accounts page.")
	case errors.Is(err, storage.ErrFull), errors.Is(err, errNoSpace):
		writeError(w, http.StatusInsufficientStorage, "There isn't enough free space for this file.")
	default:
		log.Printf("%s: %v", action, err)
		writeError(w, http.StatusServiceUnavailable, "Google can't be reached right now.")
	}
}

// hashSteps continues a checksum over a piece and returns its state at the
// start, after every step and at the end.
func hashSteps(start, piece []byte, step int64) ([]byte, error) {
	h := sha256.New()
	if start != nil {
		if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(start); err != nil {
			return nil, err
		}
	}
	var states bytes.Buffer
	for {
		state, err := h.(encoding.BinaryMarshaler).MarshalBinary()
		if err != nil {
			return nil, err
		}
		states.Write(state)
		if len(piece) == 0 {
			return states.Bytes(), nil
		}
		n := min(int(step), len(piece))
		h.Write(piece[:n])
		piece = piece[n:]
	}
}

// hashAt returns the checksum's state at a position, or errRestart when it was
// never known there.
func hashAt(u store.Upload, position, step int64) ([]byte, error) {
	empty, err := sha256.New().(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return nil, err
	}
	size := int64(len(empty))
	index := (position - u.HashedFrom) / step
	if (position-u.HashedFrom)%step != 0 {
		if position != u.Size {
			return nil, errRestart
		}
		index++ // the end of the file
	}
	if position < u.HashedFrom || (index+1)*size > int64(len(u.Hashes)) {
		return nil, errRestart
	}
	return u.Hashes[index*size : (index+1)*size], nil
}

func finishHash(state []byte) (string, error) {
	h := sha256.New()
	if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(state); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
