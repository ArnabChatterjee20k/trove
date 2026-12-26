// Package storagetest holds the tests every storage adapter must pass.
package storagetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"testing"
	"time"

	"trove/internal/storage"
)

// Run checks an adapter connected to an empty account.
func Run(t *testing.T, connect func(t *testing.T) storage.Adapter) {
	t.Run("upload in pieces, list and download", func(t *testing.T) {
		a := connect(t)
		content := pattern(2*a.PieceSize() + 123)
		file := upload(t, a, "photo.jpg", content)

		sum := sha256.Sum256(content)
		if file.SHA256 != hex.EncodeToString(sum[:]) || file.Size != int64(len(content)) {
			t.Fatalf("wrong checksum or size: %+v", file)
		}
		if !file.Modified.Equal(modified) {
			t.Fatalf("modified = %v, want %v", file.Modified, modified)
		}
		if file.ParentID != "" {
			t.Fatalf("parent = %q, want none for the top folder", file.ParentID)
		}
		if got := listAll(t, a); len(got) != 1 || got[0].ID != file.ID {
			t.Fatalf("list = %+v, want only %s", got, file.ID)
		}
		if got, err := a.Stat(t.Context(), file.ID); err != nil || got != file {
			t.Fatalf("stat = %+v, %v, want %+v", got, err, file)
		}
		if got := download(t, a, file.ID); !bytes.Equal(got, content) {
			t.Fatalf("downloaded %d different bytes", len(got))
		}
	})

	t.Run("move and rename at once", func(t *testing.T) {
		a := connect(t)
		file := upload(t, a, "a.txt", []byte("text"))
		folder, err := a.CreateFolder(t.Context(), "Old", "")
		if err != nil {
			t.Fatal(err)
		}
		file.Name, file.ParentID = "b.txt", folder.ID
		for range 2 { // again changes nothing
			if got, err := a.MoveAs(t.Context(), file.ID, folder.ID, "b.txt", file.Modified); err != nil || got != file {
				t.Fatalf("moved = %+v, %v, want %+v", got, err, file)
			}
		}
	})

	t.Run("the current version", func(t *testing.T) {
		a := connect(t)
		id := upload(t, a, "notes.txt", []byte("text")).ID
		versions, err := a.Versions(t.Context(), id)
		if err != nil || len(versions) != 1 || versions[0].Size != 4 || !versions[0].Kept {
			t.Fatalf("versions = %+v, %v", versions, err)
		}
		r, _, err := a.OpenVersion(t.Context(), id, versions[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Close() }()
		if got, err := io.ReadAll(r); err != nil || string(got) != "text" {
			t.Fatalf("got %q, %v", got, err)
		}
		if _, err := a.Versions(t.Context(), "unknown"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("versions of nothing: %v", err)
		}
	})

	t.Run("part of a file", func(t *testing.T) {
		a := connect(t)
		id := upload(t, a, "video.mp4", []byte("0123456789")).ID
		for _, test := range []struct {
			offset, length int64
			want           string
		}{{0, -1, "0123456789"}, {4, -1, "456789"}, {4, 3, "456"}, {8, 100, "89"}} {
			r, total, err := a.OpenPart(t.Context(), id, test.offset, test.length)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil || string(got) != test.want || total != 10 {
				t.Fatalf("%d bytes from %d = %q of %d, %v", test.length, test.offset, got, total, err)
			}
		}
		if _, _, err := a.OpenPart(t.Context(), id, 10, -1); !errors.Is(err, storage.ErrBadPart) {
			t.Fatalf("after the end: %v", err)
		}
	})

	t.Run("empty file", func(t *testing.T) {
		a := connect(t)
		file := upload(t, a, "empty.txt", nil)
		if got := download(t, a, file.ID); len(got) != 0 {
			t.Fatalf("got %d bytes, want none", len(got))
		}
	})

	t.Run("continue an interrupted upload", func(t *testing.T) {
		a := connect(t)
		content := pattern(2 * a.PieceSize())
		total := int64(len(content))
		session := start(t, a, "video.mp4", total)

		p, err := a.UploadProgress(t.Context(), session, total)
		if err != nil || p.Received != 0 || p.File != nil {
			t.Fatalf("before the first piece: %+v, %v", p, err)
		}
		if _, err = a.UploadPiece(t.Context(), session, 0, total, content[:a.PieceSize()]); err != nil {
			t.Fatal(err)
		}
		p, err = a.UploadProgress(t.Context(), session, total)
		if err != nil || p.Received != a.PieceSize() || p.File != nil {
			t.Fatalf("after one piece: %+v, %v", p, err)
		}
		p, err = a.UploadPiece(t.Context(), session, p.Received, total, content[p.Received:])
		if err != nil || p.File == nil {
			t.Fatalf("after the last piece: %+v, %v", p, err)
		}
		if got := download(t, a, p.File.ID); !bytes.Equal(got, content) {
			t.Fatal("content changed")
		}
	})

	t.Run("refuse a piece of the wrong size", func(t *testing.T) {
		a := connect(t)
		total := 2 * a.PieceSize()
		session := start(t, a, "bad.bin", total)
		_, err := a.UploadPiece(t.Context(), session, 0, total, pattern(a.PieceSize()-1))
		if !errors.Is(err, storage.ErrBadPiece) {
			t.Fatalf("err = %v, want ErrBadPiece", err)
		}
	})

	t.Run("changes since a cursor", func(t *testing.T) {
		a := connect(t)
		upload(t, a, "before.txt", []byte("1"))
		cursor, err := a.Cursor(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		after := upload(t, a, "after.txt", []byte("2"))
		changes, err := a.Changes(t.Context(), cursor)
		if err != nil || len(changes.Changed) != 1 || changes.Changed[0] != after || len(changes.Removed) != 0 || changes.More {
			t.Fatalf("changes = %+v, %v, want only %+v", changes, err, after)
		}
		changes, err = a.Changes(t.Context(), changes.Cursor)
		if err != nil || len(changes.Changed) != 0 {
			t.Fatalf("second time: %+v, %v, want nothing", changes, err)
		}
	})

	t.Run("create folders", func(t *testing.T) {
		a := connect(t)
		trip, err := a.CreateFolder(t.Context(), "Trip", "")
		if err != nil || !trip.IsFolder || trip.Name != "Trip" || trip.ParentID != "" {
			t.Fatalf("got %+v, %v", trip, err)
		}
		day, err := a.CreateFolder(t.Context(), "Day 1", trip.ID)
		if err != nil || day.ParentID != trip.ID {
			t.Fatalf("got %+v, %v, want it in %s", day, err, trip.ID)
		}
		if got, err := a.Stat(t.Context(), day.ID); err != nil || got != day {
			t.Fatalf("stat = %+v, %v, want %+v", got, err, day)
		}
	})

	t.Run("move", func(t *testing.T) {
		a := connect(t)
		file := upload(t, a, "a.txt", []byte("1"))
		folder, err := a.CreateFolder(t.Context(), "Trip", "")
		if err != nil {
			t.Fatal(err)
		}
		for _, parent := range []string{folder.ID, folder.ID, ""} {
			file.ParentID = parent
			if got, err := a.Move(t.Context(), file.ID, parent); err != nil || got != file {
				t.Fatalf("to %q: %+v, %v, want %+v", parent, got, err, file)
			}
		}
	})

	t.Run("list the trash and restore", func(t *testing.T) {
		a := connect(t)
		folder, err := a.CreateFolder(t.Context(), "Trip", "")
		if err != nil {
			t.Fatal(err)
		}
		file := upload(t, a, "a.txt", []byte("1"))
		if file, err = a.Move(t.Context(), file.ID, folder.ID); err != nil {
			t.Fatal(err)
		}
		wantTrash := func(want ...string) {
			t.Helper()
			page, err := a.ListTrash(t.Context(), "")
			var got []string
			for _, f := range page.Files {
				got = append(got, f.ID)
			}
			slices.Sort(got)
			slices.Sort(want)
			if err != nil || !slices.Equal(got, want) {
				t.Fatalf("trash = %v, %v, want %v", got, err, want)
			}
		}
		wantTrash()
		if err := a.Trash(t.Context(), folder.ID); err != nil {
			t.Fatal(err)
		}
		wantTrash(folder.ID) // the file is only there because of its folder
		if _, err := a.Restore(t.Context(), folder.ID); err != nil {
			t.Fatal(err)
		}
		if err := a.Trash(t.Context(), file.ID); err != nil {
			t.Fatal(err)
		}
		wantTrash(file.ID)
		if got, err := a.Restore(t.Context(), file.ID); err != nil || got != file {
			t.Fatalf("restored %+v, %v, want %+v", got, err, file)
		}
		wantTrash()
	})

	t.Run("rename", func(t *testing.T) {
		a := connect(t)
		want := upload(t, a, "old.txt", []byte("1"))
		want.Name = "new.txt"
		if got, err := a.Rename(t.Context(), want.ID, "new.txt", modified); err != nil || got != want {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
		if err := a.Trash(t.Context(), want.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Rename(t.Context(), want.ID, "x", modified); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("in the trash: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("trash", func(t *testing.T) {
		a := connect(t)
		file := upload(t, a, "old.txt", []byte("1"))
		if err := a.Trash(t.Context(), file.ID); err != nil {
			t.Fatal(err)
		}
		if got := listAll(t, a); len(got) != 0 {
			t.Fatalf("list = %+v, want nothing", got)
		}
		if _, err := a.Stat(t.Context(), file.ID); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("stat: err = %v, want ErrNotFound", err)
		}
		if err := a.Trash(t.Context(), "does-not-exist"); !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("missing file", func(t *testing.T) {
		_, _, err := connect(t).Open(t.Context(), "does-not-exist")
		if !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	})

	t.Run("space grows by the uploaded size", func(t *testing.T) {
		a := connect(t)
		before, err := a.Space(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		upload(t, a, "a.bin", pattern(1000))
		after, err := a.Space(t.Context())
		if err != nil || after.Used-before.Used != 1000 {
			t.Fatalf("before %+v, after %+v, %v", before, after, err)
		}
	})
}

var modified = time.Date(2020, 5, 17, 10, 30, 0, 0, time.UTC)

func pattern(n int64) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}

func start(t *testing.T, a storage.Adapter, name string, size int64) string {
	t.Helper()
	session, err := a.StartUpload(t.Context(), storage.NewFile{
		Name: name, MIMEType: "application/octet-stream", Size: size, Modified: modified,
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func upload(t *testing.T, a storage.Adapter, name string, content []byte) storage.File {
	t.Helper()
	total := int64(len(content))
	session := start(t, a, name, total)
	for offset := int64(0); ; {
		end := min(offset+a.PieceSize(), total)
		p, err := a.UploadPiece(t.Context(), session, offset, total, content[offset:end])
		if err != nil {
			t.Fatal(err)
		}
		if p.File != nil {
			return *p.File
		}
		if p.Received <= offset {
			t.Fatalf("no progress at byte %d", offset)
		}
		offset = p.Received
	}
}

func listAll(t *testing.T, a storage.Adapter) []storage.File {
	t.Helper()
	var all []storage.File
	for token := ""; ; {
		page, err := a.List(t.Context(), token)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page.Files...)
		if token = page.Next; token == "" {
			return all
		}
	}
}

func download(t *testing.T, a storage.Adapter, id string) []byte {
	t.Helper()
	r, size, err := a.Open(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b, err := io.ReadAll(r)
	if err != nil || (size >= 0 && size != int64(len(b))) {
		t.Fatalf("read %d bytes of %d, %v", len(b), size, err)
	}
	return b
}
