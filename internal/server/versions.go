package server

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

type versionJSON struct {
	// FileID is set when the version is a file of its own, else ID.
	FileID   string    `json:"fileId,omitempty"`
	ID       string    `json:"id,omitempty"`
	Modified time.Time `json:"modified"`
	Size     int64     `json:"size"`
	Kept     bool      `json:"kept"`
}

// olderVersions is the folder next to a file where Trove puts what was replaced.
// Unlike Google's own versions, nothing deletes these after 30 days.
const olderVersions = "Older versions"

// olderName adds the time of a version, so it isn't mistaken for the current one.
func olderName(name string, modified time.Time) string {
	extension := path.Ext(name)
	if extension == name {
		extension = ""
	}
	return strings.TrimSuffix(name, extension) + modified.UTC().Format(" (2006-01-02 15.04)") + extension
}

// setAside moves the older file with the name of a new one away. It leaves
// everything alone when it isn't clear which file was replaced.
func (s *server) setAside(ctx context.Context, adapter storage.Adapter, u store.Upload, newID string) error {
	like := u
	if u.FolderID == "" { // the top folders of all accounts are shown as one
		like.AccountID = ""
	}
	named, err := s.Store.FindNamed(ctx, like)
	if err != nil {
		return err
	}
	isNew := func(f store.StoredFile) bool { return f.AccountID == u.AccountID && f.ID == newID }
	if len(named) != 2 || !slices.ContainsFunc(named, isNew) { // the owner can have renamed the new one
		return nil
	}
	older := slices.DeleteFunc(named, isNew)[0]
	if older.AccountID != u.AccountID {
		return nil // files stay in their account
	}
	now, err := adapter.Stat(ctx, older.ID)
	if errors.Is(err, storage.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if now.Name != u.Name || now.ParentID != u.FolderID || !now.Modified.Before(u.Modified) {
		return nil
	}
	folder, err := s.ensureFolder(ctx, u.AccountID, u.FolderID, olderVersions, 0)
	if err != nil {
		return err
	}
	moved, err := adapter.MoveAs(ctx, now.ID, folder.ID, olderName(now.Name, now.Modified), now.Modified)
	if err != nil {
		// Only the answer may be lost.
		var again error
		if moved, again = adapter.Stat(ctx, now.ID); again != nil || moved.ParentID != folder.ID {
			return err
		}
	}
	return s.Store.UpdateFile(ctx, u.AccountID, moved)
}

// setAsideVersions finds what setAside moved for a file.
func (s *server) setAsideVersions(ctx context.Context, accountID string, file storage.File) ([]versionJSON, error) {
	folders, err := s.Store.FindFolders(ctx, accountID, file.ParentID, olderVersions)
	if err != nil {
		return nil, err
	}
	var versions []versionJSON
	for _, folder := range folders {
		files, err := s.Store.Folder(ctx, accountID, folder.ID)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f.Name == olderName(file.Name, f.Modified) {
				versions = append(versions, versionJSON{FileID: f.ID, Modified: f.Modified, Size: f.Size, Kept: true})
			}
		}
	}
	return versions, nil
}

// listVersions answers with the older versions only, newest first.
func (s *server) listVersions(w http.ResponseWriter, r *http.Request) {
	ctx, accountID := r.Context(), r.PathValue("account")
	file, err := s.Store.File(ctx, accountID, r.PathValue("file"))
	var adapter storage.Adapter
	if err == nil {
		adapter, err = s.adapterByID(ctx, accountID)
	}
	var versions []storage.Version
	if err == nil {
		versions, err = adapter.Versions(ctx, file.ID)
	}
	var answer []versionJSON
	if err == nil {
		answer, err = s.setAsideVersions(ctx, accountID, file)
	}
	if err != nil {
		openError(w, err)
		return
	}
	for _, v := range versions[min(1, len(versions)):] {
		answer = append(answer, versionJSON{ID: v.ID, Modified: v.Modified, Size: v.Size, Kept: v.Kept})
	}
	slices.SortStableFunc(answer, func(a, b versionJSON) int { return b.Modified.Compare(a.Modified) })
	writeJSON(w, map[string]any{"versions": append([]versionJSON{}, answer...)})
}

// downloadVersion sends an earlier content, with its time in the name so it is
// not mistaken for the current one.
func (s *server) downloadVersion(w http.ResponseWriter, r *http.Request) {
	ctx, accountID, fileID := r.Context(), r.PathValue("account"), r.PathValue("file")
	file, err := s.Store.File(ctx, accountID, fileID)
	var adapter storage.Adapter
	if err == nil {
		adapter, err = s.adapterByID(ctx, accountID)
	}
	var versions []storage.Version
	if err == nil {
		versions, err = adapter.Versions(ctx, fileID)
	}
	if err != nil {
		openError(w, err)
		return
	}
	for _, v := range versions {
		if v.ID != r.PathValue("version") {
			continue
		}
		content, size, err := adapter.OpenVersion(ctx, fileID, v.ID)
		if err != nil {
			openError(w, err)
			return
		}
		defer func() { _ = content.Close() }()
		sendDownload(w, r, olderName(file.Name, v.Modified), content, size)
		return
	}
	writeError(w, http.StatusNotFound, "Google has deleted this version.")
}
