package store_test

import (
	"bytes"
	"os"
	"path/filepath"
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
