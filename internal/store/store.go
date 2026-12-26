// Package store keeps Trove's own data in one SQLite file.
package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"database/sql"
	"fmt"
	"net/url"
	"time"

	_ "modernc.org/sqlite" // database driver
)

// migrations run once each, in order. Never change one that was released; add another.
var migrations = []string{
	`CREATE TABLE sessions (
		token_hash BLOB PRIMARY KEY,
		expires_at INTEGER NOT NULL
	) STRICT`,
	`CREATE TABLE accounts (
		id TEXT PRIMARY KEY,
		email TEXT NOT NULL,
		secret BLOB NOT NULL
	) STRICT`,
	`ALTER TABLE accounts ADD COLUMN cursor TEXT NOT NULL DEFAULT '';
	ALTER TABLE accounts ADD COLUMN listed_at INTEGER NOT NULL DEFAULT 0;
	CREATE TABLE files (
		account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
		id TEXT NOT NULL,
		parent_id TEXT NOT NULL,
		name TEXT NOT NULL,
		mime_type TEXT NOT NULL,
		is_folder INTEGER NOT NULL,
		size INTEGER NOT NULL,
		modified INTEGER NOT NULL, -- milliseconds
		sha256 TEXT NOT NULL,
		PRIMARY KEY (account_id, id)
	) STRICT, WITHOUT ROWID;
	CREATE INDEX files_by_parent ON files (account_id, parent_id)`,
	`ALTER TABLE files ADD COLUMN web_url TEXT NOT NULL DEFAULT '';
	UPDATE accounts SET listed_at = 0`,
	`CREATE TABLE uploads (
		id TEXT PRIMARY KEY,
		account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
		folder_id TEXT NOT NULL,
		name TEXT NOT NULL,
		size INTEGER NOT NULL,
		modified INTEGER NOT NULL, -- milliseconds
		session BLOB NOT NULL,
		started_at INTEGER NOT NULL,
		received INTEGER NOT NULL DEFAULT 0,
		unanswered INTEGER NOT NULL DEFAULT 0,
		hashed_from INTEGER NOT NULL DEFAULT 0,
		hashes BLOB NOT NULL
	) STRICT`,
	`CREATE TABLE copies (
		account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
		folder_id TEXT NOT NULL,
		to_account_id TEXT NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
		to_folder_id TEXT NOT NULL,
		complete_at INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (account_id, folder_id)
	) STRICT`,
}

// Store is an open database.
type Store struct {
	db     *sql.DB
	cipher cipher.AEAD
}

// Open opens the database at path, creating or upgrading it when needed.
// The 32-byte key encrypts account secrets.
func Open(ctx context.Context, path string, key []byte) (*Store, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", Opaque: url.PathEscape(path), RawQuery: "_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)"}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite has one writer; one connection avoids lock errors
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	return &Store{db: db, cipher: aead}, nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("made by a newer Trove (version %d)", version)
	}
	for ; version < len(migrations); version++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, migrations[version])
		if err == nil {
			_, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+1))
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// AddSession remembers a login and drops the expired ones.
func (s *Store) AddSession(ctx context.Context, tokenHash []byte, now, expires time.Time) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "INSERT INTO sessions (token_hash, expires_at) VALUES (?, ?)", tokenHash, expires.Unix())
	return err
}

// HasSession reports whether a login is still valid.
func (s *Store) HasSession(ctx context.Context, tokenHash []byte, now time.Time) (bool, error) {
	var found bool
	err := s.db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM sessions WHERE token_hash = ? AND expires_at > ?)", tokenHash, now.Unix()).Scan(&found)
	return found, err
}

// RemoveSession ends a login.
func (s *Store) RemoveSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
	return err
}
