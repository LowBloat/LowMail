package store

import (
	"fmt"
	"strings"

	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

const pgpSchema = `
CREATE TABLE IF NOT EXISTS pgp_secret (
    owner TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    email TEXT NOT NULL,
    user_id TEXT NOT NULL,
    added_at INTEGER NOT NULL,
    armored TEXT NOT NULL,
    PRIMARY KEY (owner, fingerprint)
);
CREATE TABLE IF NOT EXISTS pgp_public (
    owner TEXT NOT NULL,
    email TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    key_ids TEXT NOT NULL,
    user_id TEXT NOT NULL,
    source TEXT NOT NULL,
    prefer_encrypt INTEGER NOT NULL DEFAULT 0,
    seen_at INTEGER NOT NULL,
    armored TEXT NOT NULL,
    PRIMARY KEY (owner, email)
);
`

// SecretKeyRecord is one of the account's OpenPGP secret keys, kept only as
// OpenPGP exports it protected by its passphrase.
type SecretKeyRecord struct {
	Fingerprint string
	// Email is the address the key is bound to (lower case).
	Email   string
	UserID  string
	AddedAt int64
	// Armored is passphrase-protected.
	Armored string
}

// String leaves the key itself out of logs and error messages.
func (r SecretKeyRecord) String() string {
	return fmt.Sprintf("SecretKeyRecord{%s %s ..}", r.Fingerprint, r.Email)
}

// GoString is String, for %#v.
func (r SecretKeyRecord) GoString() string { return r.String() }

// PublicKeyRecord is a correspondent's public key for one address.
type PublicKeyRecord struct {
	// Email in lower case.
	Email       string
	Fingerprint string
	// KeyIDs of the key and its subkeys, upper-case hex.
	KeyIDs []string
	UserID string
	// Source is import, attachment, wkd or autocrypt.
	Source string
	// PreferEncrypt is Autocrypt's prefer-encrypt=mutual.
	PreferEncrypt bool
	// SeenAt, in milliseconds: for Autocrypt the date of the newest message
	// that carried the key, otherwise when it was added.
	SeenAt  int64
	Armored string
}

// PGPSecrets are the secret keys of an owner, the oldest first.
func (s *Store) PGPSecrets(owner string) ([]SecretKeyRecord, error) {
	return s.all(func(r sqlite.Row) SecretKeyRecord {
		return SecretKeyRecord{Fingerprint: r.Text(0), Email: r.Text(1), UserID: r.Text(2), AddedAt: r.Int64(3), Armored: r.Text(4)}
	}, "SELECT fingerprint, email, user_id, added_at, armored FROM pgp_secret WHERE owner = ?1 ORDER BY added_at, fingerprint", owner)
}

// SavePGPSecret keeps a secret key; one already there keeps the date it was
// added.
func (s *Store) SavePGPSecret(owner string, record *SecretKeyRecord) error {
	_, err := s.exec(`INSERT INTO pgp_secret (owner, fingerprint, email, user_id, added_at, armored) VALUES (?1, ?2, ?3, ?4, ?5, ?6)
		ON CONFLICT (owner, fingerprint) DO UPDATE SET email = excluded.email, user_id = excluded.user_id, armored = excluded.armored`,
		owner, record.Fingerprint, record.Email, record.UserID, record.AddedAt, record.Armored)
	return err
}

// DeletePGPSecret removes a secret key; false when it was not there.
func (s *Store) DeletePGPSecret(owner, fingerprint string) (bool, error) {
	n, err := s.exec("DELETE FROM pgp_secret WHERE owner = ?1 AND fingerprint = ?2", owner, fingerprint)
	return n > 0, err
}

const publicKeyColumns = "email, fingerprint, key_ids, user_id, source, prefer_encrypt, seen_at, armored"

func readPublicKey(r sqlite.Row) PublicKeyRecord {
	return PublicKeyRecord{
		Email: r.Text(0), Fingerprint: r.Text(1), KeyIDs: strings.Fields(r.Text(2)), UserID: r.Text(3), Source: r.Text(4),
		PreferEncrypt: r.Bool(5), SeenAt: r.Int64(6), Armored: r.Text(7),
	}
}

// PGPPublics are the public keys of an owner's correspondents, by address.
func (s *Store) PGPPublics(owner string) ([]PublicKeyRecord, error) {
	return s.all(readPublicKey, "SELECT "+publicKeyColumns+" FROM pgp_public WHERE owner = ?1 ORDER BY email", owner)
}

// PGPPublic is the public key of an address; nil when there is none.
func (s *Store) PGPPublic(owner, email string) (*PublicKeyRecord, error) {
	record, ok, err := s.first(readPublicKey, "SELECT "+publicKeyColumns+" FROM pgp_public WHERE owner = ?1 AND email = ?2",
		owner, asciiLower(strings.TrimSpace(email)))
	if err != nil || !ok {
		return nil, err
	}
	return &record, nil
}

// SavePGPPublic keeps the public key of an address, replacing the one it had.
func (s *Store) SavePGPPublic(owner string, record *PublicKeyRecord) error {
	_, err := s.exec(`INSERT INTO pgp_public (owner, email, fingerprint, key_ids, user_id, source, prefer_encrypt, seen_at, armored)
		VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9)
		ON CONFLICT (owner, email) DO UPDATE SET fingerprint = excluded.fingerprint, key_ids = excluded.key_ids,
		  user_id = excluded.user_id, source = excluded.source, prefer_encrypt = excluded.prefer_encrypt,
		  seen_at = excluded.seen_at, armored = excluded.armored`,
		owner, asciiLower(record.Email), record.Fingerprint, strings.Join(record.KeyIDs, " "), record.UserID, record.Source,
		record.PreferEncrypt, record.SeenAt, record.Armored)
	return err
}

// DeletePGPPublic removes the public key of an address; false when it had
// none.
func (s *Store) DeletePGPPublic(owner, email string) (bool, error) {
	n, err := s.exec("DELETE FROM pgp_public WHERE owner = ?1 AND email = ?2", owner, asciiLower(strings.TrimSpace(email)))
	return n > 0, err
}
