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

const contactColumns = "data, id, collected, updated_at"

// readContact reads contactColumns; nil when the data cannot be decoded.
func readContact(r sqlite.Row) *model.Contact {
	contact, ok := sqlite.Decode[model.Contact](r.Text(0))
	if !ok {
		return nil
	}
	contact.ID, contact.Collected, contact.UpdatedAt = r.Text(1), r.Bool(2), r.Int64(3)
	return &contact
}

// containing is the LIKE pattern of what contains q.
func containing(q string) string {
	return "%" + strings.NewReplacer("%", `\%`, "_", `\_`).Replace(q) + "%"
}

// Contacts whose name or addresses contain query, by name; the ones
// collected from sent mail, when asked for, after the others.
func (s *Store) Contacts(owner, query string, includeCollected bool, limit int) ([]model.Contact, error) {
	rows, err := s.all(readContact, "SELECT "+contactColumns+` FROM contacts
		WHERE owner = ?1 AND (?2 = 1 OR collected = 0)
		  AND (lower(name) LIKE ?3 ESCAPE '\' OR lower(emails) LIKE ?3 ESCAPE '\')
		ORDER BY collected, lower(name), lower(emails) LIMIT ?4`,
		owner, includeCollected, containing(lower(strings.TrimSpace(query))), limit)
	return present(rows), err
}

// Suggest is the recipients for the address field: saved contacts first,
// then addresses collected from sent mail, most used first.
func (s *Store) Suggest(owner, query string, limit int) ([]model.Address, error) {
	q := lower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	rows, err := s.all(readContact, "SELECT "+contactColumns+` FROM contacts WHERE owner = ?1
		  AND (lower(name) LIKE ?2 ESCAPE '\' OR lower(emails) LIKE ?2 ESCAPE '\')
		ORDER BY collected, uses DESC, lower(name) LIMIT ?3`, owner, containing(q), limit*2)
	if err != nil {
		return nil, err
	}
	var out []model.Address
	for _, contact := range present(rows) {
		nameMatches := strings.Contains(lower(contact.Name), q)
		for _, email := range contact.Emails {
			known := func(a model.Address) bool { return asciiLower(a.Email) == asciiLower(email) }
			if (nameMatches || strings.Contains(lower(email), q)) && !slices.ContainsFunc(out, known) {
				out = append(out, model.NewAddress(contact.Name, email))
			}
		}
		if len(out) >= limit {
			return out[:limit], nil
		}
	}
	return out, nil
}

// asciiLower lower-cases A to Z only.
func asciiLower(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		return c
	}, s)
}

// Contact by id; a NotFound error when there is none.
func (s *Store) Contact(owner, id string) (*model.Contact, error) {
	contact, ok, err := s.first(readContact, "SELECT "+contactColumns+" FROM contacts WHERE owner = ?1 AND id = ?2", owner, id)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return nil, apperr.NewNotFound("Not found.")
	case contact == nil:
		return nil, apperr.NewNotFound("Contact not found.")
	}
	return contact, nil
}

const insertContact = `INSERT INTO contacts (owner, id, name, emails, collected, uses, updated_at, data)
	VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)`

// SaveContact adds a contact, or replaces the one with the same id, and the
// entries collected for its addresses with it.
func (s *Store) SaveContact(owner string, contact model.Contact) (model.Contact, error) {
	trim := func(list []string) []string {
		out := make([]string, 0, len(list))
		for _, v := range list {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	contact.Emails, contact.Phones = trim(contact.Emails), trim(contact.Phones)
	contact.Name = strings.TrimSpace(contact.Name)
	for _, email := range contact.Emails {
		if err := address.Validate(email); err != nil {
			return contact, err
		}
	}
	if contact.Name == "" && len(contact.Emails) == 0 {
		return contact, apperr.NewInvalid("Enter a name or an e-mail address.")
	}
	if contact.ID == "" {
		contact.ID = uuid.NewV4().String()
	}
	contact.UpdatedAt = nowMs()
	data, err := sqlite.Encode(contact)
	if err != nil {
		return contact, err
	}
	err = s.tx(func(c *sqlite.Conn) error {
		for _, email := range contact.Emails {
			if _, err := c.Exec("DELETE FROM contacts WHERE owner = ?1 AND collected = 1 AND lower(emails) = ?2 AND id != ?3",
				owner, lower(email), contact.ID); err != nil {
				return err
			}
		}
		_, err := c.Exec(insertContact+`
			ON CONFLICT (owner, id) DO UPDATE SET name = excluded.name, emails = excluded.emails,
			  collected = excluded.collected, updated_at = excluded.updated_at, data = excluded.data`,
			owner, contact.ID, contact.Name, lower(strings.Join(contact.Emails, " ")), contact.Collected, 0, contact.UpdatedAt, data)
		return err
	})
	return contact, err
}

// DeleteContacts removes contacts by id.
func (s *Store) DeleteContacts(owner string, ids []string) error {
	return s.tx(func(c *sqlite.Conn) error {
		for _, id := range ids {
			if _, err := c.Exec("DELETE FROM contacts WHERE owner = ?1 AND id = ?2", owner, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// ContactDomains are the domains of every contact, saved or collected from
// sent mail (the people the user writes to), lower-case, sorted and without
// repeats.
func (s *Store) ContactDomains(owner string) ([]string, error) {
	rows, err := s.all(sqlite.Text, "SELECT emails FROM contacts WHERE owner = ?1", owner)
	if err != nil {
		return nil, err
	}
	domains := []string{}
	for _, emails := range rows {
		for email := range strings.FieldsSeq(emails) {
			if domain, ok := address.DomainOf(email); ok {
				domains = append(domains, domain)
			}
		}
	}
	slices.Sort(domains)
	return slices.Compact(domains), nil
}

// Collect remembers recipients of sent mail for address suggestions.
func (s *Store) Collect(owner string, addresses []model.Address) error {
	return s.tx(func(c *sqlite.Conn) error {
		for _, a := range addresses {
			email := lower(strings.TrimSpace(a.Email))
			if email == "" {
				continue
			}
			id, ok, err := c.First(sqlite.Text, "SELECT id FROM contacts WHERE owner = ?1 AND (' ' || lower(emails) || ' ') LIKE ?2",
				owner, "% "+email+" %")
			if err != nil {
				return err
			}
			if ok {
				if _, err := c.Exec("UPDATE contacts SET uses = uses + 1 WHERE owner = ?1 AND id = ?2", owner, id); err != nil {
					return err
				}
				continue
			}
			contact := model.Contact{
				ID: uuid.NewV4().String(), Name: model.Str(a.Name), Emails: []string{strings.TrimSpace(a.Email)},
				Collected: true, UpdatedAt: nowMs(),
			}
			data, err := sqlite.Encode(contact)
			if err != nil {
				return err
			}
			if _, err := c.Exec(insertContact, owner, contact.ID, contact.Name, email, true, 1, contact.UpdatedAt, data); err != nil {
				return err
			}
		}
		return nil
	})
}

// ContactGroups are the groups of the saved contacts, sorted.
func (s *Store) ContactGroups(owner string) ([]string, error) {
	contacts, err := s.Contacts(owner, "", false, 100_000)
	if err != nil {
		return nil, err
	}
	groups := []string{}
	for _, c := range contacts {
		groups = append(groups, c.Groups...)
	}
	slices.SortStableFunc(groups, func(a, b string) int { return strings.Compare(lower(a), lower(b)) })
	return slices.Compact(groups), nil
}

// MarkUnsubscribed remembers that the user unsubscribed from a list
// (model.UnsubscribeInfo.List) and returns when, in milliseconds.
func (s *Store) MarkUnsubscribed(owner, list string, method model.UnsubscribeMethod) (int64, error) {
	at := nowMs()
	_, err := s.exec(`INSERT INTO unsubscribed (owner, list, method, at) VALUES (?1, ?2, ?3, ?4)
		ON CONFLICT (owner, list) DO UPDATE SET method = excluded.method, at = excluded.at`, owner, list, string(method), at)
	return at, err
}

// UnsubscribedAt is when the user unsubscribed from a list; nil if they did
// not.
func (s *Store) UnsubscribedAt(owner, list string) (*int64, error) {
	at, _, err := s.first(func(r sqlite.Row) *int64 { return r.Int64Ptr(0) },
		"SELECT at FROM unsubscribed WHERE owner = ?1 AND list = ?2", owner, list)
	return at, err
}
