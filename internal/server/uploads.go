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
	"fmt"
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

	// pieceTime is enough for a piece at 30 KB per second.
	pieceTime = 5 * time.Minute

	// partial is added to a file's name until its checksum was compared. Until
	// then its modified time is wrong too, see uncheckedTime. One rename sets
	// both, so a file with the right name and time is a good copy, whatever
	// Trove forgets and even if the owner removes the ending by hand. Only files
	// with this ending that the owner didn't touch may be moved to the trash by
	// themselves.
	partial = ".trove-partial"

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
	// Two tabs starting the same file must end up with one upload.
	defer s.starts.lock(fmt.Sprintf("%q", []any{u.AccountID, u.FolderID, u.Name, u.Size, u.Modified.UnixMilli()}))()

	// An unfinished upload comes before the file list: its file can already be
	// listed without having been compared.
	earlier, err := s.Store.FindUpload(ctx, u)
	if err == nil {
		var progress progressJSON
		progress, err = s.askProgress(ctx, earlier.ID)
		if err == nil {
			return progress, nil
		}
	}
	if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, errRestart) &&
		!errors.Is(err, errDamaged) && !errors.Is(err, storage.ErrFull) {
		return progressJSON{}, err
	}
	if unchanged, err := s.isUnchanged(ctx, u); err != nil || unchanged {
		return progressJSON{Received: u.Size, Done: true, Unchanged: true}, err
	}

	if u.AccountID == "" {
		if u.AccountID, err = s.accountFor(ctx, u); err != nil {
			return progressJSON{}, err
		}
	}
	adapter, err := s.adapterByID(ctx, u.AccountID)
	if err != nil {
		return progressJSON{}, err
	}
	if u.FolderID != "" { // a file put into a trashed folder would be lost
		if folder, err := adapter.Stat(ctx, u.FolderID); err != nil || !folder.IsFolder {
			return progressJSON{}, cmp.Or(err, storage.ErrNotFound)
		}
	}
	u.ID = rand.Text()
	u.Session, err = adapter.StartUpload(ctx, storage.NewFile{
		Name: u.Name + partial, ParentID: u.FolderID, MIMEType: mimeType, Size: u.Size, Modified: uncheckedTime(u),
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

// isUnchanged reports whether the same file is already there. The saved list
// can be out of date, so the storage has the last word.
func (s *server) isUnchanged(ctx context.Context, u store.Upload) (bool, error) {
	found, err := s.Store.FindFiles(ctx, u)
	if err != nil {
		return false, err
	}
	for _, f := range found {
		adapter, err := s.adapterByID(ctx, f.AccountID)
		if err != nil {
			return false, err
		}
		now, err := adapter.Stat(ctx, f.ID)
		if err == nil && now.Name == u.Name && now.ParentID == u.FolderID && now.Size == u.Size && now.Modified.Equal(u.Modified) {
			return true, nil
		}
		if errors.Is(err, storage.ErrNotFound) {
			err = s.Store.RemoveFile(ctx, f.AccountID, f.ID)
		}
		if err != nil {
			return false, err
		}
	}
	return false, nil
}

// accountFor puts a changed file where it is already, if there is space.
func (s *server) accountFor(ctx context.Context, u store.Upload) (string, error) {
	named, err := s.Store.FindNamed(ctx, u)
	if err != nil {
		return "", err
	}
	accounts, err := s.Store.Accounts(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range accounts {
		if len(named) == 1 && named[0].AccountID == a.ID {
			space, err := s.space(ctx, a)
			if err == nil && (space.Limit == 0 || space.Limit-space.Used >= u.Size) {
				return a.ID, nil
			}
		}
	}
	return s.roomiest(ctx, u.Size)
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
	return s.settle(ctx, adapter, u, progress, false, err)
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
	// A stalled browser must not keep its place forever. Not every connection
	// supports this, and then there is nothing to do about it.
	control := http.NewResponseController(w)
	_ = control.SetReadDeadline(time.Now().Add(pieceTime))
	piece, err := io.ReadAll(http.MaxBytesReader(w, r.Body, pieceBytes))
	_ = control.SetReadDeadline(time.Time{})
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
	if u.Unanswered { // more may have arrived than we know
		progress, err := adapter.UploadProgress(ctx, u.Session, u.Size)
		return s.settle(ctx, adapter, u, progress, false, err)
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
	u.HashedFrom, u.Unanswered = offset, true
	if u.Hashes, err = hashSteps(start, piece, step); err != nil {
		return progressJSON{}, err
	}
	if err := s.Store.SaveProgress(ctx, u); err != nil {
		return progressJSON{}, err
	}
	progress, err := adapter.UploadPiece(ctx, u.Session, offset, u.Size, piece)
	return s.settle(ctx, adapter, u, progress, true, err)
}

// settle records what the storage answered and finishes the upload when
// complete. fresh means that the file, if any, was completed just now.
func (s *server) settle(ctx context.Context, adapter storage.Adapter, u store.Upload, p storage.Progress, fresh bool, err error) (progressJSON, error) {
	// The storage has already acted, so record it even if the browser is gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if err == nil && p.File != nil {
		err = s.finish(ctx, adapter, u, *p.File, fresh)
		if err == nil {
			// The new file is safe now. If this fails there are two with one name.
			if err := s.setAside(ctx, adapter, u, p.File.ID); err != nil {
				log.Printf("upload %s: set the older version aside: %v", u.ID, err)
			}
			return progressJSON{ID: u.ID, Received: u.Size, Done: true}, nil
		}
	} else if err == nil {
		// The checksum states stay: a piece that seemed lost can still arrive.
		if _, err = hashAt(u, p.Received, adapter.PieceSize()); err == nil {
			u.Received, u.Unanswered = p.Received, false
			return progressJSON{ID: u.ID, Received: u.Received}, s.Store.SaveProgress(ctx, u)
		}
	}
	if errors.Is(err, storage.ErrSessionExpired) || errors.Is(err, storage.ErrNotFound) {
		err = errRestart
	}
	// After ErrFull another account can be chosen.
	if errors.Is(err, errRestart) || errors.Is(err, errDamaged) || errors.Is(err, storage.ErrFull) {
		err = cmp.Or(s.Store.RemoveUpload(ctx, u.ID), err)
	}
	return progressJSON{}, err
}

// finish compares the checksum and gives the file its real name.
func (s *server) finish(ctx context.Context, adapter storage.Adapter, u store.Upload, file storage.File, fresh bool) (err error) {
	id := file.ID
	defer func() {
		if errors.Is(err, storage.ErrNotFound) || errors.Is(err, errDamaged) { // it is in the trash
			err = cmp.Or(s.Store.RemoveFile(ctx, u.AccountID, id), err)
		}
	}()
	if !fresh || file.SHA256 == "" {
		// A finished session keeps answering with its file, whatever happened
		// to it since.
		if file, err = adapter.Stat(ctx, id); err != nil {
			return err
		}
	}
	// The owner may have renamed or edited it before it was compared.
	untouched := isUntouched(u, file)
	same, err := s.isSame(u, file, adapter.PieceSize())
	switch {
	case err != nil:
		return err
	case !same && untouched:
		return cmp.Or(adapter.Trash(ctx, id), errDamaged)
	case !same:
		return errRestart
	}
	if file.SHA256 == "" { // says nothing about the copy, so it isn't damage
		log.Printf("upload %s: stored without a checksum, compared the size only", u.ID)
	}
	name := file.Name // the owner's choice, if it was renamed
	if name == u.Name+partial {
		name = u.Name
	}
	if name != file.Name || !file.Modified.Equal(u.Modified) {
		if file, err = adapter.Rename(ctx, id, name, u.Modified); err != nil {
			return err
		}
	}
	return s.Store.FinishUpload(ctx, u, file)
}

// uncheckedTime is the modified time of a file that was not compared yet.
// The odd difference is one that two versions of a file are unlikely to have.
func uncheckedTime(u store.Upload) time.Time { return u.Modified.Add(1234567 * time.Millisecond) }

// isUntouched reports whether a file is still as Trove uploaded it, not compared
// yet and not renamed or edited by the owner.
func isUntouched(u store.Upload, file storage.File) bool {
	return file.Name == u.Name+partial && file.Modified.Equal(uncheckedTime(u))
}

// isSame compares a stored file with what was sent.
func (s *server) isSame(u store.Upload, file storage.File, step int64) (bool, error) {
	state, err := hashAt(u, u.Size, step)
	if errors.Is(err, errRestart) { // pieces of different sizes got mixed up
		log.Printf("upload %s: the checksum of what was sent is unknown", u.ID)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	sum, err := finishHash(state)
	if err != nil {
		return false, err
	}
	same := file.Size == u.Size && (file.SHA256 == "" || file.SHA256 == sum)
	if !same {
		log.Printf("upload %s: sent %d bytes with checksum %s, stored %d with %s", u.ID, u.Size, sum, file.Size, file.SHA256)
	}
	return same, nil
}

func (s *server) cancelUpload(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	defer s.uploads.lock(id)()
	if u, adapter, err := s.upload(r.Context(), id); err == nil && u.Unanswered {
		// Tidy up if everything had arrived. If this fails, a file is left with
		// the partial ending.
		p, err := adapter.UploadProgress(r.Context(), u.Session, u.Size)
		if err == nil && p.File != nil {
			file, err := adapter.Stat(r.Context(), p.File.ID)
			if err == nil && isUntouched(u, file) {
				_ = adapter.Trash(r.Context(), file.ID)
			}
		}
	}
	if err := s.Store.RemoveUpload(r.Context(), id); err != nil {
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

// uploadError answers with a status the browser acts on: 503 means ask for
// the progress and go on, 410 means start the file again, anything else is final.
func uploadError(w http.ResponseWriter, action string, err error) {
	switch {
	case errors.Is(err, errRestart):
		writeError(w, http.StatusGone, "This upload has to start again.")
	case errors.Is(err, errDamaged):
		writeError(w, http.StatusBadGateway, "The copy in Google was damaged, so it was moved to the trash. Upload the file again.")
	case errors.Is(err, errPosition):
		writeError(w, http.StatusBadRequest, "This piece has the wrong size.")
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "This file, folder or account is gone.")
	case errors.Is(err, storage.ErrUnauthorized):
		writeError(w, http.StatusConflict, "Google signed this account out. Connect it again on the Accounts page.")
	case errors.Is(err, storage.ErrFull), errors.Is(err, errNoSpace):
		writeError(w, http.StatusInsufficientStorage, "There isn't enough free space for this file.")
	default:
		log.Printf("%s: %v", action, err)
		writeError(w, http.StatusServiceUnavailable, "Google can't be reached right now.")
	}
}

// stateSize is the length of one saved checksum state.
var stateSize = func() int {
	state, err := hashSteps(nil, nil, 1)
	if err != nil {
		panic(err) // SHA-256 states can always be saved
	}
	return len(state)
}()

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
	size := int64(stateSize)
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
