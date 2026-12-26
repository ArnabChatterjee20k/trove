package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"trove/internal/storage"
	"trove/internal/store"
)

type folderJSON struct {
	AccountID string `json:"accountId"`
	ID        string `json:"id"`
}

// makeFolder makes sure a folder exists. Asking again gives the same one, so
// that uploading a folder again finds the files that are already there.
func (s *server) makeFolder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AccountID string `json:"accountId"` // empty: where it is already, or the one with the most space
		ParentID  string `json:"parentId"`  // empty: the top folder
		Name      string `json:"name"`
		Size      int64  `json:"size"` // how much will be put into it, to choose the account
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil ||
		body.Name == "" || body.Size < 0 || (body.ParentID != "" && body.AccountID == "") {
		writeError(w, http.StatusBadRequest, "This folder needs a name.")
		return
	}
	folder, err := s.ensureFolder(r.Context(), body.AccountID, body.ParentID, body.Name, body.Size)
	if err != nil {
		uploadError(w, "make folder", err)
		return
	}
	writeJSON(w, folder)
}

func (s *server) ensureFolder(ctx context.Context, accountID, parentID, name string, size int64) (folderJSON, error) {
	defer s.folders.lock(fmt.Sprintf("%q", []string{parentID, name}))()

	if err := s.findLostFolders(ctx, accountID); err != nil {
		return folderJSON{}, err
	}
	// The saved list can be out of date, so the storage has the last word.
	found, err := s.Store.FindFolders(ctx, accountID, parentID, name)
	if err != nil {
		return folderJSON{}, err
	}
	for _, f := range found {
		adapter, err := s.adapterByID(ctx, f.AccountID)
		if err != nil {
			return folderJSON{}, err
		}
		now, err := adapter.Stat(ctx, f.ID)
		switch {
		case errors.Is(err, storage.ErrNotFound):
			if err := s.Store.RemoveFile(ctx, f.AccountID, f.ID); err != nil {
				return folderJSON{}, err
			}
		case err != nil:
			return folderJSON{}, err
		case now.Name == name && now.ParentID == parentID:
			return folderJSON{f.AccountID, f.ID}, nil
		}
	}

	if accountID == "" {
		if accountID, err = s.roomiest(ctx, size); err != nil {
			return folderJSON{}, err
		}
	}
	adapter, err := s.adapterByID(ctx, accountID)
	if err != nil {
		return folderJSON{}, err
	}
	if parentID != "" { // a folder made in a trashed one would be lost
		if parent, err := adapter.Stat(ctx, parentID); err != nil || !parent.IsFolder {
			return folderJSON{}, cmp.Or(err, storage.ErrNotFound)
		}
	}
	// Finish and list it even if the browser is gone, or a second one is made.
	ctx = context.WithoutCancel(ctx)
	folder, err := adapter.CreateFolder(ctx, name, parentID)
	if err == nil {
		err = s.Store.AddFile(ctx, accountID, folder)
	}
	if err != nil {
		s.lost.Store(accountID, true)
		return folderJSON{}, err
	}
	return folderJSON{accountID, folder.ID}, nil
}

// findLostFolders updates the list of accounts where making a folder failed.
// It can be there all the same, and making it again would give two.
func (s *server) findLostFolders(ctx context.Context, accountID string) error {
	accounts, err := s.Store.Accounts(ctx)
	if err != nil {
		return err
	}
	for _, a := range accounts {
		if accountID != "" && accountID != a.ID {
			continue
		}
		if err := s.findLostIn(ctx, a); err != nil {
			return err
		}
	}
	return nil
}

func (s *server) findLostIn(ctx context.Context, a store.ConnectedAccount) error {
	// Others wait here until the list is up to date again.
	defer s.finding.lock(a.ID)()
	// The mark goes first, so one that is set during the sync stays.
	if _, lost := s.lost.LoadAndDelete(a.ID); !lost {
		return nil
	}
	if problem := s.syncAccount(ctx, a); problem != "" {
		s.lost.Store(a.ID, true)
		return errors.New(problem)
	}
	return nil
}
