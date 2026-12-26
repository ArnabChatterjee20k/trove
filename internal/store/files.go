package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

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
		if err := showOrphans(ctx, tx, accountID, files); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE accounts SET cursor = ?, listed_at = ? WHERE id = ?",
			state.Cursor, state.ListedAt.Unix(), accountID)
		return err
	})
}

// ApplyChanges updates an account's file list. It reports whether a folder may
// have appeared or disappeared: the files inside are not always named, so
// everything has to be listed again. The next Sync does that even if this one
// fails. Right after a full list, any changed folder counts, because it may
// have appeared while listing.
func (s *Store) ApplyChanges(ctx context.Context, accountID string, changes storage.Changes, justListed bool) (listAgain bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		isKnownFolder := func(id string) (known bool, err error) {
			err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM files WHERE account_id = ? AND id = ? AND is_folder)",
				accountID, id).Scan(&known)
			return known, err
		}
		for _, f := range changes.Changed {
			if f.IsFolder {
				known, err := isKnownFolder(f.ID)
				if err != nil {
					return err
				}
				listAgain = listAgain || justListed || !known
			}
		}
		for _, id := range changes.Removed {
			known, err := isKnownFolder(id)
			if err != nil {
				return err
			}
			listAgain = listAgain || known
			if _, err := tx.ExecContext(ctx, "DELETE FROM files WHERE account_id = ? AND id = ?", accountID, id); err != nil {
				return err
			}
		}
		if err := putFiles(ctx, tx, accountID, changes.Changed); err != nil {
			return err
		}
		if err := showOrphans(ctx, tx, accountID, changes.Changed); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE accounts SET cursor = ?,
			listed_at = CASE WHEN ? THEN 0 ELSE listed_at END WHERE id = ?`, changes.Cursor, listAgain, accountID)
		return err
	})
	return listAgain, err
}

// showOrphans moves files whose folder is not in the list, such as someone
// else's shared folder, to the top folder. They would be invisible otherwise.
func showOrphans(ctx context.Context, tx *sql.Tx, accountID string, files []storage.File) error {
	update, err := tx.PrepareContext(ctx, `UPDATE files SET parent_id = '' WHERE account_id = ? AND id = ? AND NOT EXISTS (
		SELECT 1 FROM files AS folder
		WHERE folder.account_id = files.account_id AND folder.id = files.parent_id AND folder.is_folder)`)
	if err != nil {
		return err
	}
	defer func() { _ = update.Close() }()
	for _, f := range files {
		if f.ParentID == "" {
			continue
		}
		if _, err := update.ExecContext(ctx, accountID, f.ID); err != nil {
			return err
		}
	}
	return nil
}

const fileColumns = "id, parent_id, name, mime_type, is_folder, size, modified, sha256, web_url"

// Folder returns what is directly inside a folder. An empty folderID means the
// top folder.
func (s *Store) Folder(ctx context.Context, accountID, folderID string) ([]storage.File, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT "+fileColumns+" FROM files WHERE account_id = ? AND parent_id = ?", accountID, folderID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var files []storage.File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, rows.Err()
}

// FindFolders returns the listed folders with this name and place, in a fixed
// order. An empty accountID matches every account.
func (s *Store) FindFolders(ctx context.Context, accountID, parentID, name string) ([]StoredFile, error) {
	return s.findFiles(ctx, `WHERE (account_id = ?1 OR ?1 = '') AND parent_id = ?2 AND name = ?3 AND is_folder
		ORDER BY account_id, id`, accountID, parentID, name)
}

// AddFile puts one file on the list.
func (s *Store) AddFile(ctx context.Context, accountID string, f storage.File) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := putFiles(ctx, tx, accountID, []storage.File{f}); err != nil {
			return err
		}
		return showOrphans(ctx, tx, accountID, []storage.File{f})
	})
}

// UpdateFile puts a changed or restored file on the list. A folder that was not
// listed can have files in it that aren't either, so everything is listed again
// at the next sync.
func (s *Store) UpdateFile(ctx context.Context, accountID string, f storage.File) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if f.IsFolder {
			if _, err := tx.ExecContext(ctx, `UPDATE accounts SET listed_at = 0 WHERE id = ?1
				AND NOT EXISTS (SELECT 1 FROM files WHERE account_id = ?1 AND id = ?2)`, accountID, f.ID); err != nil {
				return err
			}
		}
		if err := putFiles(ctx, tx, accountID, []storage.File{f}); err != nil {
			return err
		}
		return showOrphans(ctx, tx, accountID, []storage.File{f})
	})
}

// tree is a file or folder ?2 of account ?1 with everything in it. CROSS JOIN
// makes SQLite start with the folder. Otherwise it reads the account's whole
// list again for every file, which takes minutes in a big account.
const (
	tree = `WITH RECURSIVE tree (id) AS (
		VALUES (?2)
		UNION SELECT files.id FROM tree CROSS JOIN files ON files.account_id = ?1 AND files.parent_id = tree.id
	) `
	removeTree  = tree + "DELETE FROM files WHERE account_id = ?1 AND id IN (SELECT id FROM tree)"
	whereInTree = "WHERE account_id = ?1 AND parent_id IN (" + tree + "SELECT id FROM tree)"
)

// RemoveTree takes a file off the list, or a folder with everything in it.
func (s *Store) RemoveTree(ctx context.Context, accountID, id string) error {
	_, err := s.db.ExecContext(ctx, removeTree, accountID, id)
	return err
}

func (s *Store) findFiles(ctx context.Context, where string, args ...any) ([]StoredFile, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT account_id, "+fileColumns+" FROM files "+where, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var found []StoredFile
	for rows.Next() {
		var f StoredFile
		if f.File, err = scanFile(rows, &f.AccountID); err != nil {
			return nil, err
		}
		found = append(found, f)
	}
	return found, rows.Err()
}

// Tree returns everything in a folder and its subfolders, as it is at one
// moment. Reading folder by folder can miss a file that is moved meanwhile.
func (s *Store) Tree(ctx context.Context, accountID, folderID string) ([]StoredFile, error) {
	return s.findFiles(ctx, whereInTree, accountID, folderID)
}

// SimpleName is the same for names that differ only in upper and lower case, or
// in how accents are written: Macs use the other way.
func SimpleName(name string) string {
	return norm.NFC.String(cases.Fold().String(strings.ToLower(norm.NFC.String(name))))
}

// Search returns the files of every account with all the words in their name,
// in any order. SQLite only ignores case for English letters, so Go compares.
func (s *Store) Search(ctx context.Context, words []string) ([]StoredFile, error) {
	wanted := make([]string, len(words))
	for i, word := range words {
		wanted[i] = SimpleName(word)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT account_id, "+fileColumns+" FROM files")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var found []StoredFile
	for rows.Next() {
		var f StoredFile
		if f.File, err = scanFile(rows, &f.AccountID); err != nil {
			return nil, err
		}
		name := SimpleName(f.Name)
		if !slices.ContainsFunc(wanted, func(word string) bool { return !strings.Contains(name, word) }) {
			found = append(found, f)
		}
	}
	return found, rows.Err()
}

// File returns one file, or storage.ErrNotFound.
func (s *Store) File(ctx context.Context, accountID, id string) (storage.File, error) {
	f, err := scanFile(s.db.QueryRowContext(ctx,
		"SELECT "+fileColumns+" FROM files WHERE account_id = ? AND id = ?", accountID, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = storage.ErrNotFound
	}
	return f, err
}

// scanFile reads fileColumns, after any columns that come first.
func scanFile(row interface{ Scan(...any) error }, first ...any) (storage.File, error) {
	var f storage.File
	var modified int64
	err := row.Scan(append(first, &f.ID, &f.ParentID, &f.Name, &f.MIMEType, &f.IsFolder, &f.Size, &modified, &f.SHA256, &f.WebURL)...)
	f.Modified = time.UnixMilli(modified).UTC()
	return f, err
}

func putFiles(ctx context.Context, tx *sql.Tx, accountID string, files []storage.File) error {
	insert, err := tx.PrepareContext(ctx, `INSERT OR REPLACE INTO files
		(account_id, id, parent_id, name, mime_type, is_folder, size, modified, sha256, web_url) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer func() { _ = insert.Close() }()
	for _, f := range files {
		if _, err := insert.ExecContext(ctx, accountID, f.ID, f.ParentID, f.Name, f.MIMEType, f.IsFolder,
			f.Size, f.Modified.UnixMilli(), f.SHA256, f.WebURL); err != nil {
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
