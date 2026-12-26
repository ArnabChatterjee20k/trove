package store

import (
	"context"
	"database/sql"
	"time"

	"trove/internal/storage"
)

// SyncState says how current an account's file list is.
type SyncState struct {
	Cursor   string    // empty until the first full list
	ListedAt time.Time // when everything was last listed
}

// SyncState returns the state of one account.
func (s *Store) SyncState(ctx context.Context, accountID string) (SyncState, error) {
	var state SyncState
	var listedAt int64
	err := s.db.QueryRowContext(ctx, "SELECT cursor, listed_at FROM accounts WHERE id = ?", accountID).Scan(&state.Cursor, &listedAt)
	state.ListedAt = time.Unix(listedAt, 0)
	return state, err
}

// ReplaceFiles swaps an account's whole file list for a new one.
func (s *Store) ReplaceFiles(ctx context.Context, accountID string, files []storage.File, state SyncState) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM files WHERE account_id = ?", accountID); err != nil {
			return err
		}
		if err := putFiles(ctx, tx, accountID, files); err != nil {
			return err
		}
		// A parent outside the list, such as someone else's folder, would hide
		// the file. Show it in the top folder instead.
		if _, err := tx.ExecContext(ctx, `UPDATE files SET parent_id = '' WHERE account_id = ?1 AND parent_id <> ''
			AND parent_id NOT IN (SELECT id FROM files WHERE account_id = ?1 AND is_folder)`, accountID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE accounts SET cursor = ?, listed_at = ? WHERE id = ?",
			state.Cursor, state.ListedAt.Unix(), accountID)
		return err
	})
}

// ApplyChanges updates an account's file list. It reports whether a folder
// appeared that was not listed before. A restored folder looks like that, and
// its files are not named, so everything has to be listed again. The next Sync
// does that even if this one fails.
//
// Files inside a removed folder stay stored but can't be reached.
func (s *Store) ApplyChanges(ctx context.Context, accountID string, changes storage.Changes) (newFolder bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		for _, f := range changes.Changed {
			if !f.IsFolder || newFolder {
				continue
			}
			if err := tx.QueryRowContext(ctx, "SELECT NOT EXISTS (SELECT 1 FROM files WHERE account_id = ? AND id = ?)",
				accountID, f.ID).Scan(&newFolder); err != nil {
				return err
			}
		}
		for _, id := range changes.Removed {
			if _, err := tx.ExecContext(ctx, "DELETE FROM files WHERE account_id = ? AND id = ?", accountID, id); err != nil {
				return err
			}
		}
		if err := putFiles(ctx, tx, accountID, changes.Changed); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE accounts SET cursor = ?,
			listed_at = CASE WHEN ? THEN 0 ELSE listed_at END WHERE id = ?`, changes.Cursor, newFolder, accountID)
		return err
	})
	return newFolder, err
}

// Folder returns what is directly inside a folder, folders first. An empty
// folderID means the top folder.
func (s *Store) Folder(ctx context.Context, accountID, folderID string) ([]storage.File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, parent_id, name, mime_type, is_folder, size, modified, sha256
		FROM files WHERE account_id = ? AND parent_id = ?
		ORDER BY is_folder DESC, name COLLATE NOCASE, id`, accountID, folderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var files []storage.File
	for rows.Next() {
		var f storage.File
		var modified int64
		if err := rows.Scan(&f.ID, &f.ParentID, &f.Name, &f.MIMEType, &f.IsFolder, &f.Size, &modified, &f.SHA256); err != nil {
			return nil, err
		}
		f.Modified = time.UnixMilli(modified).UTC()
		files = append(files, f)
	}
	return files, rows.Err()
}

func putFiles(ctx context.Context, tx *sql.Tx, accountID string, files []storage.File) error {
	insert, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO files
		(account_id, id, parent_id, name, mime_type, is_folder, size, modified, sha256) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	for _, f := range files {
		if _, err := insert.ExecContext(ctx, accountID, f.ID, f.ParentID, f.Name, f.MIMEType, f.IsFolder,
			f.Size, f.Modified.UnixMilli(), f.SHA256); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) inTx(ctx context.Context, do func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := do(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
