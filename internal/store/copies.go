package store

import (
	"context"
	"time"
)

// Copy is a folder of which a second copy is kept in another account.
type Copy struct {
	AccountID, FolderID     string
	ToAccountID, ToFolderID string
	// CompleteAt is when everything was last found to be copied, or zero.
	CompleteAt time.Time
}

// SaveCopy adds a copy, or replaces the one of the same folder.
func (s *Store) SaveCopy(ctx context.Context, c Copy) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO copies (account_id, folder_id, to_account_id, to_folder_id) VALUES (?, ?, ?, ?)
		ON CONFLICT DO UPDATE SET to_account_id = excluded.to_account_id, to_folder_id = excluded.to_folder_id, complete_at = 0`,
		c.AccountID, c.FolderID, c.ToAccountID, c.ToFolderID)
	return err
}

// MoveCopy notes the new folder of a copy, unless the owner stopped or changed
// it meanwhile.
func (s *Store) MoveCopy(ctx context.Context, c Copy, toFolderID string) (bool, error) {
	result, err := s.db.ExecContext(ctx, "UPDATE copies SET to_folder_id = ?, complete_at = 0 WHERE account_id = ? AND folder_id = ? AND to_account_id = ? AND to_folder_id = ?",
		toFolderID, c.AccountID, c.FolderID, c.ToAccountID, c.ToFolderID)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// CompleteCopy notes that everything is copied, unless the copy was changed.
func (s *Store) CompleteCopy(ctx context.Context, c Copy, at time.Time) error {
	_, err := s.db.ExecContext(ctx, "UPDATE copies SET complete_at = ? WHERE account_id = ? AND folder_id = ? AND to_account_id = ? AND to_folder_id = ?",
		at.Unix(), c.AccountID, c.FolderID, c.ToAccountID, c.ToFolderID)
	return err
}

// RemoveCopy stops keeping a copy. The files stay.
func (s *Store) RemoveCopy(ctx context.Context, accountID, folderID string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM copies WHERE account_id = ? AND folder_id = ?", accountID, folderID)
	return err
}

// Copies returns every copy.
func (s *Store) Copies(ctx context.Context) ([]Copy, error) {
	rows, err := s.db.QueryContext(ctx,
		"SELECT account_id, folder_id, to_account_id, to_folder_id, complete_at FROM copies ORDER BY account_id, folder_id")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var copies []Copy
	for rows.Next() {
		var c Copy
		var at int64
		if err := rows.Scan(&c.AccountID, &c.FolderID, &c.ToAccountID, &c.ToFolderID, &at); err != nil {
			return nil, err
		}
		if at > 0 {
			c.CompleteAt = time.Unix(at, 0)
		}
		copies = append(copies, c)
	}
	return copies, rows.Err()
}
