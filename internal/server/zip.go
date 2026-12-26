package server

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"trove/internal/storage"
	"trove/internal/store"
)

// zipEntry is a file or folder and where it goes in a ZIP.
type zipEntry struct {
	storage.File
	path string
}

// downloadFolder sends a folder as a ZIP while reading it, so nothing is stored.
func (s *server) downloadFolder(w http.ResponseWriter, r *http.Request) {
	ctx, accountID := r.Context(), r.PathValue("account")
	folder, err := s.Store.File(ctx, accountID, r.PathValue("file"))
	if err == nil && !folder.IsFolder {
		err = storage.ErrNotFound
	}
	var adapter storage.Adapter
	if err == nil {
		adapter, err = s.adapterByID(ctx, accountID)
	}
	if err == nil {
		// Problems with the account can only be explained before the ZIP starts.
		_, err = adapter.Stat(ctx, folder.ID)
	}
	var entries []zipEntry
	if err == nil {
		entries, err = s.zipEntries(ctx, accountID, folder.ID)
	}
	if err != nil {
		openError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": folder.Name + ".zip"}))
	w.Header().Set("Cache-Control", "no-store")
	if err := s.writeZip(ctx, w, adapter, entries); err != nil {
		if ctx.Err() == nil {
			log.Printf("download folder: %v", err)
		}
		panic(http.ErrAbortHandler) // so it never looks complete
	}
}

// zipEntries lists everything in a folder, each folder before what is in it.
func (s *server) zipEntries(ctx context.Context, accountID, folderID string) ([]zipEntry, error) {
	files, err := s.Store.Tree(ctx, accountID, folderID)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b store.StoredFile) int { return strings.Compare(a.Name+"\x00"+a.ID, b.Name+"\x00"+b.ID) })
	inFolder := map[string][]storage.File{}
	for _, f := range files {
		inFolder[f.ParentID] = append(inFolder[f.ParentID], f.File)
	}
	entries := make([]zipEntry, 0, len(files))
	var add func(folderID, inside string)
	add = func(folderID, inside string) {
		taken := map[string]int{}
		if inside == "" {
			taken[store.SimpleName(missingNote)] = 2
		}
		content := inFolder[folderID]
		delete(inFolder, folderID) // ends a loop, should there ever be one
		for _, f := range content {
			entry := zipEntry{f, inside + freeName(f.Name, taken)}
			entries = append(entries, entry)
			if f.IsFolder {
				add(f.ID, entry.path+"/")
			}
		}
	}
	add(folderID, "")
	return entries, nil
}

var windowsDevice = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9]) *(\.|$)`)

// freeName makes a name safe to unpack on every system, and different from the
// others in its folder. Drive allows slashes, very long names and the same name
// twice. taken holds the next number to try for each name.
func freeName(name string, taken map[string]int) string {
	name = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(name, ". ") // Windows drops these; it also covers ".."
	const longest = 200                  // bytes; systems allow 255
	extension := path.Ext(name)
	if extension == name || len(extension) > 20 {
		extension = ""
	}
	stem := strings.TrimSuffix(name, extension)
	if len(stem) > longest {
		stem = strings.TrimRight(strings.ToValidUTF8(stem[:longest], ""), ". ")
	}
	if stem == "" || windowsDevice.MatchString(stem+extension) {
		stem = "_" + stem
	}
	name = stem + extension
	key := store.SimpleName(name)
	free := name
	for i := max(taken[key], 2); taken[store.SimpleName(free)] > 0; i++ {
		free = fmt.Sprintf("%s (%d)%s", stem, i, extension)
		taken[key] = i + 1
	}
	taken[store.SimpleName(free)] = max(taken[store.SimpleName(free)], 2)
	return free
}

const missingNote = "Not included.txt"

func (s *server) writeZip(ctx context.Context, w io.Writer, adapter storage.Adapter, entries []zipEntry) error {
	z := zip.NewWriter(w)
	var missing []string
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.path, Modified: entry.Modified}
		if entry.IsFolder {
			header.Name += "/"
			if _, err := z.CreateHeader(header); err != nil {
				return err
			}
			continue
		}
		if entry.WebURL != "" {
			missing = append(missing, entry.path+": only exists online, at "+entry.WebURL)
			continue
		}
		// Stored as it is: photos and videos don't get smaller.
		start := func() (io.Writer, error) { return z.CreateHeader(header) }
		err := s.copyFile(ctx, start, adapter, entry.File)
		if errors.Is(err, storage.ErrNotFound) {
			missing = append(missing, entry.path+": was deleted in the meantime")
			continue
		}
		if errors.Is(err, storage.ErrRefused) {
			missing = append(missing, entry.path+": Google refuses to hand it out")
			continue
		}
		if err != nil {
			return err
		}
	}
	if len(missing) > 0 {
		note, err := z.Create(missingNote)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(note, strings.Join(missing, "\r\n")+"\r\n"); err != nil {
			return err
		}
	}
	return z.Close()
}

var errChanged = errors.New("a file changed while it was downloaded")

// copyFile copies a whole file to where start says. When the connection drops
// it continues where it stopped, and then checks that the parts belong together.
// ErrNotFound and ErrRefused mean that start was not called.
func (s *server) copyFile(ctx context.Context, start func() (io.Writer, error), adapter storage.Adapter, f storage.File) error {
	var to io.Writer
	sum := sha256.New()
	var done, size int64
	joined := false
	for try := 0; ; try++ {
		var content io.ReadCloser
		var err error
		if done == 0 {
			content, size, err = adapter.Open(ctx, f.ID)
		} else {
			joined = true
			var total int64
			content, total, err = adapter.OpenPart(ctx, f.ID, done, -1)
			if err == nil && total != size {
				_ = content.Close()
				return errChanged
			}
		}
		if err == nil && to == nil {
			if to, err = start(); err != nil {
				_ = content.Close()
				return err
			}
		}
		if err == nil {
			w := &failing{Writer: io.MultiWriter(to, sum)}
			var n int64
			n, err = io.Copy(w, content)
			_ = content.Close()
			done += n
			if n > 0 {
				try = 0 // a big file may see many drops
			}
			if err == nil {
				if joined && hex.EncodeToString(sum.Sum(nil)) != f.SHA256 {
					return errChanged
				}
				return nil
			}
			if w.failed {
				return err
			}
		}
		switch {
		case to != nil && (errors.Is(err, storage.ErrNotFound) || errors.Is(err, storage.ErrRefused)), errors.Is(err, storage.ErrBadPart):
			return errChanged
		case errors.Is(err, storage.ErrNotFound), errors.Is(err, storage.ErrRefused), errors.Is(err, storage.ErrUnauthorized), try == 5, size < 0 && done > 0:
			return err
		}
		if err := s.Wait(ctx, time.Second<<try); err != nil {
			return err
		}
	}
}

// failing remembers that writing failed: then the browser is gone, not Google.
type failing struct {
	io.Writer
	failed bool
}

func (f *failing) Write(p []byte) (int, error) {
	n, err := f.Writer.Write(p)
	f.failed = f.failed || err != nil
	return n, err
}
