package server

import (
	"net/http"
	"path"
	"strings"
	"time"

	"trove/internal/storage"
)

type versionJSON struct {
	ID       string    `json:"id"`
	Modified time.Time `json:"modified"`
	Size     int64     `json:"size"`
	Kept     bool      `json:"kept"`
}

func (s *server) listVersions(w http.ResponseWriter, r *http.Request) {
	adapter, err := s.adapterByID(r.Context(), r.PathValue("account"))
	var versions []storage.Version
	if err == nil {
		versions, err = adapter.Versions(r.Context(), r.PathValue("file"))
	}
	if err != nil {
		openError(w, err)
		return
	}
	answer := make([]versionJSON, len(versions))
	for i, v := range versions {
		answer[i] = versionJSON(v)
	}
	writeJSON(w, map[string]any{"versions": answer})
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
		extension := path.Ext(file.Name)
		name := strings.TrimSuffix(file.Name, extension) + v.Modified.UTC().Format(" (2006-01-02 15.04)") + extension
		sendDownload(w, r, name, content, size)
		return
	}
	writeError(w, http.StatusNotFound, "Google has deleted this version.")
}
