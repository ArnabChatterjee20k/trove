package store

import (
	"context"
	"log"

	"trove/internal/storage"
)

// SaveAccount adds an account, or replaces its secret when it is reconnected.
func (s *Store) SaveAccount(ctx context.Context, a storage.Account, secret string) error {
	sealed := s.cipher.Seal(nil, nil, []byte(secret), []byte(a.ID))
	_, err := s.db.ExecContext(ctx, `INSERT INTO accounts (id, email, secret) VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET email = excluded.email, secret = excluded.secret`, a.ID, a.Email, sealed)
	return err
}

// ConnectedAccount is an account with its secret. The secret is empty when it
// was encrypted with another key, so the account must be reconnected.
type ConnectedAccount struct {
	storage.Account
	Secret string
}

// Accounts returns every connected account, in the order they were added.
func (s *Store) Accounts(ctx context.Context) ([]ConnectedAccount, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, email, secret FROM accounts ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var accounts []ConnectedAccount
	for rows.Next() {
		var a ConnectedAccount
		var sealed []byte
		if err := rows.Scan(&a.ID, &a.Email, &sealed); err != nil {
			return nil, err
		}
		secret, err := s.cipher.Open(nil, nil, sealed, []byte(a.ID))
		if err != nil {
			log.Printf("account %s was saved with another TROVE_KEY", a.ID)
		}
		a.Secret = string(secret)
		accounts = append(accounts, a)
	}
	return accounts, rows.Err()
}

// RemoveAccount forgets an account. Its files stay where they are.
func (s *Store) RemoveAccount(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM accounts WHERE id = ?", id)
	return err
}
