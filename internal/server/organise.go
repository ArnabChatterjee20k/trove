package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"
	"sync"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

var errIntoItself = errors.New("a folder can't be moved into itself")

// changeFile renames a file or folder, or moves it within its account.
func (s *server) changeFile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name     *string `json:"name"`
		ParentID *string `json:"parentId"` // "" is the top folder
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	if err != nil || (body.Name == nil) == (body.ParentID == nil) || (body.Name != nil && *body.Name == "") {
		writeError(w, http.StatusBadRequest, "Give a new name or a new folder.")
		return
	}
	if body.Name != nil {
		err = s.rename(r.Context(), r.PathValue("account"), r.PathValue("file"), *body.Name)
	} else {
		err = s.move(r.Context(), r.PathValue("account"), r.PathValue("file"), *body.ParentID)
	}
	switch {
	case errors.Is(err, errIntoItself):
		writeError(w, http.StatusBadRequest, "A folder can't be moved into itself.")
	case err != nil:
		uploadError(w, "change file", err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) rename(ctx context.Context, accountID, id, name string) error {
	adapter, err := s.adapterByID(ctx, accountID)
	if err != nil {
		return err
	}
	now, err := adapter.Stat(ctx, id)
	if err != nil {
		return err
	}
	// The time stays, or uploading the file again would not find it unchanged.
	renamed, err := adapter.Rename(ctx, id, name, now.Modified)
	if err != nil {
		return err
	}
	return s.Store.UpdateFile(context.WithoutCancel(ctx), accountID, renamed)
}

func (s *server) move(ctx context.Context, accountID, id, parentID string) error {
	adapter, err := s.adapterByID(ctx, accountID)
	if err != nil {
		return err
	}
	// Walk up from the new place as the storage knows it, not as it was listed.
	// The way up can end at someone else's folder, which looks like nothing.
	for parent := parentID; parent != ""; {
		if parent == id {
			return errIntoItself
		}
		folder, err := adapter.Stat(ctx, parent)
		if errors.Is(err, storage.ErrNotFound) && parent != parentID {
			break
		}
		if err != nil {
			return err
		}
		if !folder.IsFolder {
			return storage.ErrNotFound
		}
		parent = folder.ParentID
	}
	moved, err := adapter.Move(ctx, id, parentID)
	if err != nil {
		return err
	}
	return s.Store.UpdateFile(context.WithoutCancel(ctx), accountID, moved)
}

func (s *server) trashFile(w http.ResponseWriter, r *http.Request) {
	accountID, id := r.PathValue("account"), r.PathValue("file")
	adapter, err := s.adapterByID(r.Context(), accountID)
	if err == nil {
		if err = adapter.Trash(r.Context(), id); err == nil || errors.Is(err, storage.ErrNotFound) {
			err = s.Store.RemoveTree(context.WithoutCancel(r.Context()), accountID, id)
		}
	}
	if err != nil {
		uploadError(w, "move to trash", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) restoreFile(w http.ResponseWriter, r *http.Request) {
	accountID, id := r.PathValue("account"), r.PathValue("file")
	adapter, err := s.adapterByID(r.Context(), accountID)
	if err != nil {
		uploadError(w, "restore", err)
		return
	}
	file, err := adapter.Restore(r.Context(), id)
	if errors.Is(err, storage.ErrNotFound) {
		// Put it back as it was, or it would leave the list of the trash.
		err = adapter.Trash(context.WithoutCancel(r.Context()), id)
		if err != nil {
			uploadError(w, "restore", err)
			return
		}
		writeError(w, http.StatusConflict, "This can't be restored by itself. Restore the folder it was in first.")
		return
	}
	if err == nil {
		err = s.Store.UpdateFile(context.WithoutCancel(r.Context()), accountID, file)
	}
	if err != nil {
		uploadError(w, "restore", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// listTrash asks every account, because the trash is not in the saved list.
func (s *server) listTrash(w http.ResponseWriter, r *http.Request) {
	accounts, err := s.Store.Accounts(r.Context())
	if err != nil {
		internalError(w, "read accounts", err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	found, problems := make([][]fileJSON, len(accounts)), make([]string, len(accounts))
	var wait sync.WaitGroup
	for i, a := range accounts {
		wait.Go(func() {
			var err error
			if found[i], err = s.trashOf(ctx, a); err != nil {
				log.Printf("list trash of account %s: %v", a.ID, err)
				problems[i] = "Couldn't read the trash of " + a.Email + "."
			}
		})
	}
	wait.Wait()
	files := append([]fileJSON{}, slices.Concat(found...)...) // never null
	slices.SortFunc(files, inOrder)
	writeJSON(w, map[string]any{
		"files": files, "problems": slices.DeleteFunc(problems, func(p string) bool { return p == "" }),
	})
}

func (s *server) trashOf(ctx context.Context, a store.ConnectedAccount) ([]fileJSON, error) {
	adapter, err := s.adapter(a)
	if err != nil {
		return nil, err
	}
	var files []fileJSON
	for token := ""; ; {
		page, err := adapter.ListTrash(ctx, token)
		if err != nil {
			return files, err
		}
		for _, f := range page.Files {
			files = append(files, toFileJSON(a.ID, f))
		}
		if token = page.Next; token == "" {
			return files, nil
		}
	}
}
