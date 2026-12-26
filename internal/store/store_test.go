package store_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"trove/internal/storage"
	"trove/internal/store"
)

func TestAccountSecretsAreEncrypted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trove.db")
	open := func(key byte) *store.Store {
		s, err := store.Open(t.Context(), path, bytes.Repeat([]byte{key}, 32))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	secretOf := func(s *store.Store) string {
		accounts, err := s.Accounts(t.Context())
		if err != nil || len(accounts) != 1 || accounts[0].Email != "new@example.com" {
			t.Fatalf("accounts = %+v, %v", accounts, err)
		}
		return accounts[0].Secret
	}

	first := open(1)
	for _, email := range []string{"old@example.com", "new@example.com"} {
		if err := first.SaveAccount(t.Context(), storage.Account{ID: "a", Email: email}, "the-secret"); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Close(); err != nil { // also writes everything into the main file
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || bytes.Contains(raw, []byte("the-secret")) {
		t.Fatalf("secret is readable on disk, or %v", err)
	}

	again := open(1)
	if got := secretOf(again); got != "the-secret" {
		t.Fatalf("secret = %q", got)
	}
	_ = again.Close()
	otherKey := open(2)
	defer func() { _ = otherKey.Close() }()
	if got := secretOf(otherKey); got != "" {
		t.Fatalf("secret = %q with the wrong key", got)
	}
}

func TestTreeNeverMissesAMovedFile(t *testing.T) {
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "trove.db"), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.SaveAccount(t.Context(), storage.Account{ID: "a"}, "x"); err != nil {
		t.Fatal(err)
	}
	files := []storage.File{{ID: "trip", IsFolder: true}, {ID: "other", IsFolder: true}, {ID: "elsewhere", ParentID: "other"}}
	folder := func(i int) string { return fmt.Sprint("folder ", i) }
	for i := range 300 {
		files = append(files, storage.File{ID: folder(i), ParentID: "trip", IsFolder: true})
	}
	files = append(files, storage.File{ID: "x", ParentID: folder(299)})
	if err := s.ReplaceFiles(t.Context(), "a", files, store.SyncState{}); err != nil {
		t.Fatal(err)
	}

	var wait sync.WaitGroup
	wait.Go(func() {
		for i := range 200 { // back and forth between the first and the last folder
			if err := s.UpdateFile(t.Context(), "a", storage.File{ID: "x", ParentID: folder(i % 2 * 299)}); err != nil {
				t.Error(err)
			}
		}
	})
	defer wait.Wait()
	for range 50 {
		found, err := s.Tree(t.Context(), "a", "trip")
		if err != nil || len(found) != 301 {
			t.Fatalf("found %d of 301, %v", len(found), err)
		}
	}
}
