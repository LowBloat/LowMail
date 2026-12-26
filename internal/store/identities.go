package store

import (
	"slices"
	"strings"
	"uuid"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

// Identities of an owner, in the order they were added.
func (s *Store) Identities(owner string) (list []model.Identity, err error) {
	err = s.do(func(c *sqlite.Conn) error {
		list, err = identities(c, owner)
		return err
	})
	return list, err
}

func identities(c *sqlite.Conn, owner string) ([]model.Identity, error) {
	rows, err := c.All(readIdentity, "SELECT data FROM identities WHERE owner = ?1 ORDER BY position, rowid", owner)
	return present(rows), err
}

func readIdentity(r sqlite.Row) *model.Identity {
	if identity, ok := sqlite.Decode[model.Identity](r.Text(0)); ok {
		return &identity
	}
	return nil
}

// IdentitiesOrDefault is Identities, creating the default one from the
// account's address and name on first use.
func (s *Store) IdentitiesOrDefault(owner, email, name string) (list []model.Identity, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		if list, err = identities(c, owner); err != nil || len(list) > 0 {
			return err
		}
		identity := model.Identity{ID: uuid.NewV4().String(), Name: name, Email: email, IsDefault: true}
		if _, err = saveIdentity(c, owner, identity); err != nil {
			return err
		}
		list, err = identities(c, owner)
		return err
	})
	return list, err
}

// SaveIdentity adds an identity, or replaces the one with the same id. The
// first one is the default, and making another the default takes it from the
// one that was.
func (s *Store) SaveIdentity(owner string, identity model.Identity) (saved model.Identity, err error) {
	err = s.tx(func(c *sqlite.Conn) error {
		saved, err = saveIdentity(c, owner, identity)
		return err
	})
	return saved, err
}

func saveIdentity(c *sqlite.Conn, owner string, identity model.Identity) (model.Identity, error) {
	identity.Email = strings.TrimSpace(identity.Email)
	if err := address.Validate(identity.Email); err != nil {
		return identity, err
	}
	if identity.ID == "" {
		identity.ID = uuid.NewV4().String()
	}
	count, _, err := c.First(sqlite.Int64, "SELECT COUNT(*) FROM identities WHERE owner = ?1", owner)
	if err != nil {
		return identity, err
	}
	if count == 0 {
		identity.IsDefault = true
	}
	if identity.IsDefault {
		// Only one default: clear the flag on the others.
		type row struct {
			id   string
			data *model.Identity
		}
		others, err := c.All(func(r sqlite.Row) row { return row{id: r.Text(1), data: readIdentity(r)} },
			"SELECT data, id FROM identities WHERE owner = ?1 AND id != ?2", owner, identity.ID)
		if err != nil {
			return identity, err
		}
		for _, other := range others {
			if other.data == nil || !other.data.IsDefault {
				continue
			}
			other.data.IsDefault = false
			data, err := sqlite.Encode(other.data)
			if err != nil {
				return identity, err
			}
			if _, err := c.Exec("UPDATE identities SET data = ?3 WHERE owner = ?1 AND id = ?2", owner, other.id, data); err != nil {
				return identity, err
			}
		}
	}
	data, err := sqlite.Encode(identity)
	if err != nil {
		return identity, err
	}
	_, err = c.Exec(`INSERT INTO identities (owner, id, position, data) VALUES (?1, ?2, ?3, ?4)
		ON CONFLICT (owner, id) DO UPDATE SET data = excluded.data`, owner, identity.ID, count, data)
	return identity, err
}

// DeleteIdentity removes an identity that is not the last one; when it was
// the default, the first of the others is.
func (s *Store) DeleteIdentity(owner, id string) error {
	return s.tx(func(c *sqlite.Conn) error {
		list, err := identities(c, owner)
		if err != nil {
			return err
		}
		if len(list) <= 1 {
			return apperr.NewInvalid("Keep at least one identity.")
		}
		if _, err := c.Exec("DELETE FROM identities WHERE owner = ?1 AND id = ?2", owner, id); err != nil {
			return err
		}
		gone := slices.IndexFunc(list, func(i model.Identity) bool { return i.ID == id })
		if gone < 0 || !list[gone].IsDefault {
			return nil
		}
		first := slices.Delete(list, gone, gone+1)[0]
		first.IsDefault = true
		_, err = saveIdentity(c, owner, first)
		return err
	})
}
