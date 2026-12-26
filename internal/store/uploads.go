package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"trove/internal/storage"
)

// Upload is an unfinished upload.
type Upload struct {
	ID        string
	AccountID string
	FolderID  string
	Name      string
	Size      int64
	Modified  time.Time
	Session   string
	Received  int64
	// Unanswered says that a piece was sent and its answer never came.
	Unanswered bool
	// Hashes holds the state of the checksum at HashedFrom and at every step
	// after it, because a broken connection can end anywhere in a piece.
	HashedFrom int64
	Hashes     []byte
}

// AddUpload saves a new upload and drops those started before oldest, which
// their storage has forgotten by now.
func (s *Store) AddUpload(ctx context.Context, u Upload, now, oldest time.Time) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM uploads WHERE started_at < ?", oldest.Unix()); err != nil {
		return err
	}
	session := s.cipher.Seal(nil, nil, []byte(u.Session), []byte(u.ID))
	_, err := s.db.ExecContext(ctx, `INSERT INTO uploads
		(id, account_id, folder_id, name, size, modified, session, started_at, hashes) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.AccountID, u.FolderID, u.Name, u.Size, u.Modified.UnixMilli(), session, now.Unix(), u.Hashes)
	return err
}

const uploadColumns = "id, account_id, folder_id, name, size, modified, session, received, unanswered, hashed_from, hashes"

// Upload returns an unfinished upload, or storage.ErrNotFound.
func (s *Store) Upload(ctx context.Context, id string) (Upload, error) {
	return s.scanUpload(s.db.QueryRowContext(ctx, "SELECT "+uploadColumns+" FROM uploads WHERE id = ?", id))
}

// FindUpload returns an unfinished upload of the same file to the same place,
// or storage.ErrNotFound. An empty AccountID matches every account.
func (s *Store) FindUpload(ctx context.Context, like Upload) (Upload, error) {
	return s.scanUpload(s.db.QueryRowContext(ctx, "SELECT "+uploadColumns+` FROM uploads
		WHERE (account_id = ?1 OR ?1 = '') AND folder_id = ?2 AND name = ?3 AND size = ?4 AND modified = ?5
		ORDER BY started_at DESC LIMIT 1`,
		like.AccountID, like.FolderID, like.Name, like.Size, like.Modified.UnixMilli()))
}

func (s *Store) scanUpload(row *sql.Row) (Upload, error) {
	var u Upload
	var modified int64
	var sealed []byte
	err := row.Scan(&u.ID, &u.AccountID, &u.FolderID, &u.Name, &u.Size, &modified, &sealed, &u.Received, &u.Unanswered, &u.HashedFrom, &u.Hashes)
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, storage.ErrNotFound
	}
	if err != nil {
		return Upload{}, err
	}
	session, err := s.cipher.Open(nil, nil, sealed, []byte(u.ID))
	if err != nil { // another TROVE_KEY
		return Upload{}, storage.ErrNotFound
	}
	u.Session, u.Modified = string(session), time.UnixMilli(modified)
	return u, nil
}

// SaveProgress stores how far an upload is.
func (s *Store) SaveProgress(ctx context.Context, u Upload) error {
	_, err := s.db.ExecContext(ctx, "UPDATE uploads SET received = ?, unanswered = ?, hashed_from = ?, hashes = ? WHERE id = ?",
		u.Received, u.Unanswered, u.HashedFrom, u.Hashes, u.ID)
	return err
}

// RemoveUpload forgets an upload.
func (s *Store) RemoveUpload(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM uploads WHERE id = ?", id)
	return err
}

// FinishUpload forgets an upload and lists its file.
func (s *Store) FinishUpload(ctx context.Context, u Upload, file storage.File) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM uploads WHERE id = ?", u.ID); err != nil {
			return err
		}
		return putFiles(ctx, tx, u.AccountID, []storage.File{file})
	})
}

// StoredFile is a file with the account it is in.
type StoredFile struct {
	AccountID string
	storage.File
}

// FindFiles returns the listed files that look the same and are in the same
// place. An empty AccountID matches every account.
func (s *Store) FindFiles(ctx context.Context, like Upload) ([]StoredFile, error) {
	return s.findFiles(ctx, `WHERE (account_id = ?1 OR ?1 = '') AND parent_id = ?2 AND name = ?3 AND size = ?4 AND modified = ?5
		AND NOT is_folder AND web_url = ''`,
		like.AccountID, like.FolderID, like.Name, like.Size, like.Modified.UnixMilli())
}

// FindNamed returns the listed files with the same name and place, whatever is in
// them. An empty AccountID matches every account.
func (s *Store) FindNamed(ctx context.Context, like Upload) ([]StoredFile, error) {
	return s.findFiles(ctx, `WHERE (account_id = ?1 OR ?1 = '') AND parent_id = ?2 AND name = ?3
		AND NOT is_folder AND web_url = ''`, like.AccountID, like.FolderID, like.Name)
}

// RemoveFile takes a file off the list.
func (s *Store) RemoveFile(ctx context.Context, accountID, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM files WHERE account_id = ? AND id = ?", accountID, id)
	return err
}
