package store

import (
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

// Accounts of the desktop app, in the order the user gave them.
func (s *Store) Accounts() ([]model.AccountConfig, error) {
	rows, err := s.all(func(r sqlite.Row) *model.AccountConfig {
		if account, ok := sqlite.Decode[model.AccountConfig](r.Text(0)); ok {
			return &account
		}
		return nil
	}, "SELECT data FROM accounts ORDER BY position, rowid")
	return present(rows), err
}

// SaveAccount adds an account at the end, or replaces the one with the same
// id in its place.
func (s *Store) SaveAccount(account *model.AccountConfig) error {
	data, err := sqlite.Encode(account)
	if err != nil {
		return err
	}
	_, err = s.exec(`INSERT INTO accounts (id, position, data) VALUES (?1, (SELECT COUNT(*) FROM accounts), ?2)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, account.ID, data)
	return err
}

// DeleteAccount removes an account with everything kept for it.
func (s *Store) DeleteAccount(id string) error {
	return s.tx(func(c *sqlite.Conn) error {
		if _, err := c.Exec("DELETE FROM accounts WHERE id = ?1", id); err != nil {
			return err
		}
		for _, table := range ownerTables {
			if _, err := c.Exec("DELETE FROM "+table+" WHERE owner = ?1", id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReorderAccounts puts the accounts in the order of ids.
func (s *Store) ReorderAccounts(ids []string) error {
	return s.tx(func(c *sqlite.Conn) error {
		for i, id := range ids {
			if _, err := c.Exec("UPDATE accounts SET position = ?2 WHERE id = ?1", id, i); err != nil {
				return err
			}
		}
		return nil
	})
}
