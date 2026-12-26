package catalog_test

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"trove/internal/catalog"
	"trove/internal/fakegoogle"
	"trove/internal/storage"
	"trove/internal/storage/gdrive"
	"trove/internal/store"
)

type fixture struct {
	t      *testing.T
	google *fakegoogle.Google
	data   *store.Store
	drive  storage.Adapter
	now    time.Time
}

func setup(t *testing.T) *fixture {
	google := fakegoogle.New()
	server := httptest.NewServer(google)
	t.Cleanup(server.Close)
	data, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "trove.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = data.Close() })
	if err := data.SaveAccount(t.Context(), storage.Account{ID: "a"}, "secret"); err != nil {
		t.Fatal(err)
	}
	token := func(context.Context, string) (string, error) { return fakegoogle.Token, nil }
	return &fixture{t, google, data, gdrive.New(server.URL, server.Client(), token), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

// sync updates the list and returns how many times it read from Google.
func (f *fixture) sync() int {
	f.t.Helper()
	before := f.google.Reads()
	if err := catalog.Sync(f.t.Context(), f.data, "a", f.drive, f.now); err != nil {
		f.t.Fatal(err)
	}
	return f.google.Reads() - before
}

func (f *fixture) want(folder, names string) {
	f.t.Helper()
	files, err := f.data.Folder(f.t.Context(), "a", folder)
	if err != nil {
		f.t.Fatal(err)
	}
	var got []string
	for _, file := range files {
		got = append(got, file.Name)
	}
	slices.Sort(got)
	if strings.Join(got, " ") != names {
		f.t.Fatalf("folder %q has %q, want %q", folder, got, names)
	}
}

func TestSync(t *testing.T) {
	f := setup(t)
	f.google.PageSize = 2
	trip := f.google.AddFolder("Trip", "")
	f.google.AddFileIn(trip, "beach.jpg", []byte("x"))
	notes := f.google.AddFile("notes.txt", []byte("x"))
	f.google.AddFile("About.txt", []byte("x"))
	f.google.AddFileIn("someone-elses-folder", "mine.txt", []byte("x"))

	f.sync()
	f.want("", "About.txt Trip mine.txt notes.txt")
	f.want(trip, "beach.jpg")
	if n := f.sync(); n != 1 {
		t.Fatalf("a sync without changes read %d times, want 1", n)
	}

	f.google.Rename(notes, "Zebra.txt")
	f.google.AddFileIn(trip, "hotel.jpg", []byte("x"))
	f.google.Trash(trip, true)
	f.sync()
	f.want("", "About.txt Zebra.txt mine.txt")

	f.google.Trash(trip, false)
	f.sync()
	f.want("", "About.txt Trip Zebra.txt mine.txt")
	f.want(trip, "beach.jpg hotel.jpg")
}

func TestSyncListsAgain(t *testing.T) {
	f := setup(t)
	f.google.AddFile("a.txt", nil)
	f.sync()

	f.google.AddFile("b.txt", nil)
	f.google.ForgetChanges()
	f.sync()
	f.want("", "a.txt b.txt")

	f.now = f.now.Add(24 * time.Hour)
	if n := f.sync(); n != 2 { // one list, one check for changes
		t.Fatalf("daily full list read %d times, want 2", n)
	}
}

func TestRestoredFolderIsListedEvenAfterAFailure(t *testing.T) {
	f := setup(t)
	trip := f.google.AddFolder("Trip", "")
	f.google.AddFileIn(trip, "beach.jpg", nil)
	f.google.Trash(trip, true)
	f.sync()
	f.google.Trash(trip, false)

	broken := failingList{f.drive}
	if err := catalog.Sync(t.Context(), f.data, "a", broken, f.now); err == nil {
		t.Fatal("want an error")
	}
	f.sync()
	f.want(trip, "beach.jpg")
}

type failingList struct{ storage.Adapter }

func (failingList) List(context.Context, string) (storage.Page, error) {
	return storage.Page{}, storage.ErrRateLimited
}

func TestFilesInSomeoneElsesFolderStayVisible(t *testing.T) {
	f := setup(t)
	old := f.google.AddFileIn("someone-elses-folder", "old.txt", nil)
	f.sync()
	f.google.AddFileIn("someone-elses-folder", "photo.jpg", nil)
	f.google.Rename(old, "renamed.txt")
	f.sync()
	f.want("", "photo.jpg renamed.txt")
}

func TestFolderRestoredWhileListing(t *testing.T) {
	f := setup(t)
	f.google.PageSize = 1
	beach := f.google.AddFile("beach.jpg", nil)
	f.google.AddFile("1.txt", nil)
	f.google.AddFile("2.txt", nil)
	trip := f.google.AddFolder("Trip", "")
	f.google.Move(beach, trip)
	f.google.Trash(trip, true)

	// Restored after the first page: Trip is still to come, beach.jpg is not.
	during := &afterFirstPage{Adapter: f.drive, do: func() { f.google.Trash(trip, false) }}
	if err := catalog.Sync(t.Context(), f.data, "a", during, f.now); err != nil {
		t.Fatal(err)
	}
	f.sync()
	f.want(trip, "beach.jpg")
}

type afterFirstPage struct {
	storage.Adapter
	do func()
}

func (a *afterFirstPage) List(ctx context.Context, token string) (storage.Page, error) {
	page, err := a.Adapter.List(ctx, token)
	if token == "" {
		a.do()
	}
	return page, err
}
