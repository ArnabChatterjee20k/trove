package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

var errOther = errors.New("the copy has the same name, size and time, but other content")

// copier keeps second copies of important folders. Nothing in a copy is ever
// deleted, whatever happens to the original.
type copier struct {
	running sync.Mutex // one run at a time
	mu      sync.Mutex
	again   bool // a run was asked for
	busy    bool // a run is going on or about to start
	states  map[string]copyState
}

// copyState is what the owner sees of one copy. It is lost on a restart, and
// the next run finds out again.
type copyState struct {
	Running bool   `json:"running"`
	Copied  int    `json:"copied"` // files in this run
	Left    int    `json:"left"`
	Skipped int    `json:"skipped"` // documents that only exist online
	Problem string `json:"problem,omitempty"`
}

func (c *copier) set(key string, change func(*copyState)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.states == nil {
		c.states = map[string]copyState{}
	}
	state := c.states[key]
	change(&state)
	c.states[key] = state
}

func copyKey(c store.Copy) string { return c.AccountID + "/" + c.FolderID }

type copyJSON struct {
	AccountID   string     `json:"accountId"`
	FolderID    string     `json:"folderId"`
	Name        string     `json:"name"` // empty when the folder is gone
	ToAccountID string     `json:"toAccountId"`
	CompleteAt  *time.Time `json:"completeAt,omitempty"`
	copyState
}

func (s *server) listCopies(w http.ResponseWriter, r *http.Request) {
	// Read first: once this is false, the answer below is complete.
	s.copies.mu.Lock()
	busy := s.copies.busy
	s.copies.mu.Unlock()
	copies, err := s.Store.Copies(r.Context())
	if err != nil {
		internalError(w, "list copies", err)
		return
	}
	answer := make([]copyJSON, len(copies))
	for i, c := range copies {
		folder, err := s.Store.File(r.Context(), c.AccountID, c.FolderID)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			internalError(w, "list copies", err)
			return
		}
		s.copies.mu.Lock()
		state := s.copies.states[copyKey(c)]
		s.copies.mu.Unlock()
		answer[i] = copyJSON{c.AccountID, c.FolderID, folder.Name, c.ToAccountID, nil, state}
		if !c.CompleteAt.IsZero() {
			answer[i].CompleteAt = &c.CompleteAt
		}
	}
	writeJSON(w, map[string]any{"copies": answer, "busy": busy})
}

// keepCopy starts keeping a copy of a folder in another account.
func (s *server) keepCopy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ToAccountID string `json:"toAccountId"`
	}
	accountID, folderID := r.PathValue("account"), r.PathValue("file")
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil ||
		body.ToAccountID == "" || body.ToAccountID == accountID {
		writeError(w, http.StatusBadRequest, "Choose another account for the copy.")
		return
	}
	defer s.choices.lock(accountID + "/" + folderID)()
	copies, err := s.Store.Copies(r.Context())
	if err != nil {
		internalError(w, "keep copy", err)
		return
	}
	if slices.ContainsFunc(copies, func(c store.Copy) bool {
		return c.AccountID == accountID && c.FolderID == folderID && c.ToAccountID == body.ToAccountID
	}) {
		s.runCopies()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	folder, err := s.Store.File(r.Context(), accountID, folderID)
	if err == nil && !folder.IsFolder {
		err = storage.ErrNotFound
	}
	if err == nil {
		var copied bool
		if copied, err = s.hasCopy(r.Context(), accountID, folderID); copied {
			writeError(w, http.StatusConflict, "This folder holds a second copy already.")
			return
		}
	}
	c := store.Copy{AccountID: accountID, FolderID: folderID, ToAccountID: body.ToAccountID}
	if err == nil {
		c.ToFolderID, err = s.newCopyFolder(r.Context(), c, folder.Name)
	}
	if err == nil {
		err = s.Store.SaveCopy(r.Context(), c)
	}
	if err != nil {
		uploadError(w, "keep copy", err)
		return
	}
	s.runCopies()
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) stopCopy(w http.ResponseWriter, r *http.Request) {
	if err := s.Store.RemoveCopy(r.Context(), r.PathValue("account"), r.PathValue("file")); err != nil {
		internalError(w, "stop copy", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) copyNow(w http.ResponseWriter, _ *http.Request) {
	s.runCopies()
	w.WriteHeader(http.StatusAccepted)
}

// newCopyFolder makes the folder a copy goes into. It is always a new one, so
// two folders with the same name are never mixed.
func (s *server) newCopyFolder(ctx context.Context, c store.Copy, name string) (string, error) {
	accounts, err := s.Store.Accounts(ctx)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(accounts, func(a store.ConnectedAccount) bool { return a.ID == c.AccountID })
	if i < 0 {
		return "", storage.ErrNotFound
	}
	all, err := s.ensureFolder(ctx, c.ToAccountID, "", "Copies from "+accounts[i].Email, 0)
	if err != nil {
		return "", err
	}
	adapter, err := s.adapterByID(ctx, c.ToAccountID)
	if err != nil {
		return "", err
	}
	folder, err := adapter.CreateFolder(ctx, name, all.ID)
	if err != nil {
		return "", err
	}
	return folder.ID, s.Store.AddFile(ctx, c.ToAccountID, folder)
}

// runCopies brings every copy up to date in the background.
func (s *server) runCopies() {
	s.copies.mu.Lock()
	s.copies.again, s.copies.busy = true, true
	s.copies.mu.Unlock()
	go func() {
		if !s.copies.running.TryLock() {
			return // the current run starts over when it is done
		}
		for {
			s.copies.mu.Lock()
			if !s.copies.again || s.Background.Err() != nil {
				s.copies.busy = false
				s.copies.running.Unlock()
				s.copies.mu.Unlock()
				return
			}
			s.copies.again = false
			s.copies.mu.Unlock()
			copies, err := s.Store.Copies(s.Background)
			if err != nil {
				log.Printf("read copies: %v", err)
			}
			for _, c := range copies {
				s.runCopy(s.Background, c)
			}
		}
	}()
}

// copyRegularly runs until Background ends.
func (s *server) copyRegularly() {
	timer := time.NewTicker(s.CopyEvery)
	defer timer.Stop()
	for {
		s.runCopies()
		select {
		case <-timer.C:
		case <-s.Background.Done():
			return
		}
	}
}

func (s *server) runCopy(ctx context.Context, c store.Copy) {
	key := copyKey(c)
	s.copies.set(key, func(state *copyState) { *state = copyState{Running: true} })
	started := s.Now() // what is added from now on may be missing
	problem, err := s.copyFolder(ctx, &c)
	if err != nil {
		log.Printf("copy folder: %v", err)
		problem = "Google can't be reached right now. Trove will try again."
		switch {
		case errors.Is(err, storage.ErrFull):
			problem = "The account for the copy is full."
		case errors.Is(err, storage.ErrUnauthorized):
			problem = "Google signed one of the accounts out. Connect it again on the Accounts page."
		}
	}
	if problem == "" {
		if err := s.Store.CompleteCopy(ctx, c, started); err != nil {
			log.Printf("copy folder: %v", err)
		}
	}
	s.copies.set(key, func(state *copyState) { state.Running, state.Problem = false, problem })
}

// copyFolder copies what is new or changed. The problem is for the owner.
func (s *server) copyFolder(ctx context.Context, c *store.Copy) (problem string, err error) {
	accounts, err := s.Store.Accounts(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range accounts {
		if a.ID == c.AccountID || a.ID == c.ToAccountID {
			if problem := s.syncAccount(ctx, a); problem != "" {
				return problem, nil
			}
		}
	}
	folder, err := s.Store.File(ctx, c.AccountID, c.FolderID)
	if errors.Is(err, storage.ErrNotFound) {
		return "The folder is gone. Its copy is still there.", nil
	}
	if err != nil {
		return "", err
	}
	if _, err := s.Store.File(ctx, c.ToAccountID, c.ToFolderID); errors.Is(err, storage.ErrNotFound) {
		made, err := s.newCopyFolder(ctx, *c, folder.Name)
		if err != nil {
			return "", err
		}
		if kept, err := s.Store.MoveCopy(ctx, *c, made); err != nil || !kept {
			return "", err
		}
		c.ToFolderID = made
	} else if err != nil {
		return "", err
	}

	// The names from the ZIP are different from each other in every folder.
	entries, err := s.zipEntries(ctx, c.AccountID, c.FolderID)
	if err != nil {
		return "", err
	}
	copied, err := s.Store.Tree(ctx, c.ToAccountID, c.ToFolderID)
	if err != nil {
		return "", err
	}
	there := map[[2]string][]storage.File{} // by folder and name
	for _, f := range copied {
		key := [2]string{f.ParentID, f.Name}
		there[key] = append(there[key], f.File)
	}
	folders := map[string]string{".": c.ToFolderID}
	var missing []zipEntry
	skipped := 0
	for _, e := range entries {
		in := folders[path.Dir(e.path)]
		found := there[[2]string{in, path.Base(e.path)}]
		switch {
		case e.IsFolder:
			i := slices.IndexFunc(found, func(f storage.File) bool { return f.IsFolder })
			if i >= 0 {
				folders[e.path] = found[i].ID
				continue
			}
			made, err := s.ensureFolder(ctx, c.ToAccountID, in, path.Base(e.path), 0)
			if err != nil {
				return "", err
			}
			folders[e.path] = made.ID
		case strings.HasSuffix(e.Name, partial): // an upload that isn't finished
		case e.WebURL != "":
			skipped++
		case !slices.ContainsFunc(found, func(f storage.File) bool { return isCopy(f, e.File) }):
			missing = append(missing, e)
		}
	}
	key := copyKey(*c)
	s.copies.set(key, func(state *copyState) { state.Left, state.Skipped = len(missing), skipped })
	from, err := s.adapterByID(ctx, c.AccountID)
	if err != nil {
		return "", err
	}
	failed := 0
	for _, e := range missing {
		if kept, err := s.isKept(ctx, *c); err != nil || !kept {
			return "", err
		}
		u := store.Upload{
			AccountID: c.ToAccountID, FolderID: folders[path.Dir(e.path)], Name: path.Base(e.path), Size: e.Size, Modified: e.Modified,
		}
		err := s.copyOne(ctx, from, e.File, u)
		if errors.Is(err, storage.ErrFull) || errors.Is(err, storage.ErrUnauthorized) || ctx.Err() != nil {
			return "", err
		}
		s.copies.set(key, func(state *copyState) {
			if err == nil {
				state.Copied++
				state.Left--
			}
		})
		if err != nil {
			failed++
			log.Printf("copy a file: %v", err)
		}
	}
	if failed > 0 {
		return fmt.Sprintf("%d files couldn't be copied. Trove will try again.", failed), nil
	}
	return "", nil
}

// isKept reports whether the owner still wants this copy.
func (s *server) isKept(ctx context.Context, c store.Copy) (bool, error) {
	copies, err := s.Store.Copies(ctx)
	return slices.ContainsFunc(copies, func(other store.Copy) bool {
		return copyKey(other) == copyKey(c) && other.ToAccountID == c.ToAccountID && other.ToFolderID == c.ToFolderID
	}), err
}

// hasCopy reports whether a folder has to do with a copy from another account.
// Copying it back could go on forever.
func (s *server) hasCopy(ctx context.Context, accountID, folderID string) (bool, error) {
	copies, err := s.Store.Copies(ctx)
	if err != nil {
		return false, err
	}
	contains := func(outer, inner string) (bool, error) {
		tree, err := s.Store.Tree(ctx, accountID, outer)
		return outer == inner || slices.ContainsFunc(tree, func(f store.StoredFile) bool { return f.ID == inner }), err
	}
	for _, c := range copies {
		if c.ToAccountID != accountID {
			continue
		}
		for _, pair := range [][2]string{{folderID, c.ToFolderID}, {c.ToFolderID, folderID}} {
			if found, err := contains(pair[0], pair[1]); err != nil || found {
				return found, err
			}
		}
	}
	return false, nil
}

func isCopy(f, of storage.File) bool {
	if f.IsFolder || f.Size != of.Size {
		return false
	}
	if of.SHA256 == "" || f.SHA256 == "" {
		return f.Modified.Equal(of.Modified)
	}
	return f.SHA256 == of.SHA256
}

// copyOne copies a file through memory. It goes through the same steps as an
// upload from the browser, so the copy is only named like the original once its
// checksum was compared.
func (s *server) copyOne(ctx context.Context, from storage.Adapter, f storage.File, u store.Upload) error {
	for try := 0; ; try++ {
		// A piece that arrives very late can make the start of an upload unusable.
		if err := s.tryCopy(ctx, from, f, u); !errors.Is(err, errRestart) || try == 2 {
			return err
		}
	}
}

func (s *server) tryCopy(ctx context.Context, from storage.Adapter, f storage.File, u store.Upload) error {
	progress, err := s.beginUpload(ctx, u, cmp.Or(f.MIMEType, "application/octet-stream"))
	if err == nil && progress.Received > 0 && !progress.Done {
		// Left from before a restart. Its beginning can't be compared any more.
		if err = s.Store.RemoveUpload(ctx, progress.ID); err == nil {
			progress, err = s.beginUpload(ctx, u, cmp.Or(f.MIMEType, "application/octet-stream"))
		}
	}
	if err != nil {
		return err
	}
	sum := sha256.New()
	for offset := int64(0); !progress.Done; {
		piece, err := s.readPiece(ctx, from, f, offset)
		if err != nil {
			return err
		}
		sum.Write(piece)
		// Compared before the last piece, so a mixed file is never completed.
		if end := offset + int64(len(piece)); end == f.Size && f.SHA256 != "" && hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
			return cmp.Or(s.Store.RemoveUpload(ctx, progress.ID), errChanged)
		}
		if progress, err = s.sendPiece(ctx, progress.ID, offset, piece); err != nil {
			return err
		}
		offset += int64(len(piece))
	}
	// It can be done without this run: set aside from another file, or finished
	// from an earlier upload. Then the content can be a different one.
	named, err := s.Store.FindNamed(ctx, u)
	if err == nil && !slices.ContainsFunc(named, func(n store.StoredFile) bool { return isCopy(n.File, f) }) {
		err = errOther
	}
	return err
}

func (s *server) readPiece(ctx context.Context, from storage.Adapter, f storage.File, offset int64) ([]byte, error) {
	if f.Size == 0 {
		return nil, nil
	}
	piece := make([]byte, min(pieceBytes, f.Size-offset))
	for try := 0; ; try++ {
		content, total, err := from.OpenPart(ctx, f.ID, offset, int64(len(piece)))
		if err == nil {
			_, err = io.ReadFull(content, piece)
			_ = content.Close()
			if total != f.Size {
				return nil, errChanged
			}
		}
		if err == nil {
			return piece, nil
		}
		if try == 5 || isFinal(err) {
			return nil, err
		}
		if err := s.Wait(ctx, time.Second<<try); err != nil {
			return nil, err
		}
	}
}

// sendPiece sends a whole piece, also when only a part of it arrives at first.
func (s *server) sendPiece(ctx context.Context, id string, offset int64, piece []byte) (progressJSON, error) {
	end := offset + int64(len(piece))
	at := offset
	for try := 0; ; try++ {
		limit, cancel := context.WithTimeout(ctx, pieceTime)
		progress, err := s.passOn(limit, id, at, piece[at-offset:])
		cancel()
		if err == nil && (progress.Done || progress.Received == end && len(piece) > 0) {
			return progress, nil
		}
		if err != nil && (try == 5 || isFinal(err)) {
			return progress, err
		}
		if err != nil {
			if err := s.Wait(ctx, time.Second<<try); err != nil {
				return progress, err
			}
			continue // passOn asks what has arrived before it sends again
		}
		if try == 5 || progress.Received < offset || progress.Received > end {
			return progress, errRestart
		}
		at = progress.Received
	}
}

// isFinal reports whether trying again at once can't help.
func isFinal(err error) bool {
	for _, final := range []error{
		storage.ErrNotFound, storage.ErrUnauthorized, storage.ErrFull, storage.ErrRefused, storage.ErrBadPart,
		errRestart, errDamaged, errPosition, context.Canceled,
	} {
		if errors.Is(err, final) {
			return true
		}
	}
	return false
}
