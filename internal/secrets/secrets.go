// Package secrets keeps what LowMail must not write to its database: account
// passwords, the refresh tokens of accounts that sign in with their provider,
// and the keys of AI providers.
//
// On the desktop they live in the system's credential store (Windows
// Credential Manager, macOS Keychain, the Secret Service of Linux desktops),
// under the names the versions up to 0.3.0 used (Rust's keyring 3.6), so what
// those saved is still found. Android has no such store within reach of Go:
// there each secret is a file in the app's private data folder, which other
// apps cannot read and the system encrypts at rest, as Android mail apps do.
package secrets

import (
	"errors"
	"log/slog"
	"os"
	"sync"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// defaultService names LowMail in the credential store.
const defaultService = "LowMail"

// errNotFound reports that nothing is stored under an id.
var errNotFound = errors.New("not found")

// backend is one credential store. get returns errNotFound for an id it does
// not hold; has answers without asking the user to unlock anything; removing
// what is not there is no error.
type backend interface {
	get(id string) (string, error)
	has(id string) (bool, error)
	set(id, secret string) error
	remove(id string) error
}

// Store reads and writes secrets. It is safe for concurrent use; calls run one
// at a time, so the system asks for one permission at a time. A call may wait
// for the user (to unlock the keychain), so do not make it with a lock held
// that the interface needs.
type Store struct {
	mu      sync.Mutex
	backend backend
	// message of a failed Set, as the interface shows it.
	failed string
}

// PasswordID, TokenID and AIKeyID name the secrets of an account: its password,
// its OAuth refresh token and the key of its AI provider.
func PasswordID(account string) string { return account }

// TokenID: see PasswordID.
func TokenID(account string) string { return "oauth-" + account }

// AIKeyID: see PasswordID.
func AIKeyID(owner string) string { return "ai-" + owner }

// Open returns the store of this system. dataDir is the app's private data
// folder, where Android keeps the secrets; other systems do not use it.
// LOWMAIL_KEYRING_SERVICE names another set of secrets, for tests.
func Open(dataDir string) *Store {
	service := os.Getenv("LOWMAIL_KEYRING_SERVICE")
	if service == "" {
		service = defaultService
	}
	return newStore(service, dataDir)
}

// Get returns the secret stored under id. ok is false when there is none and
// when it cannot be read: the store is locked, or the user refused.
func (s *Store) Get(id string) (secret string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	secret, err := s.backend.get(id)
	if err != nil {
		if !errors.Is(err, errNotFound) {
			slog.Warn("could not read a secret", "id", id, "err", err)
		}
		return "", false
	}
	return secret, true
}

// Has reports whether a secret is stored under id, without reading it: the
// system asks the user nothing.
func (s *Store) Has(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	ok, err := s.backend.has(id)
	if err != nil {
		slog.Warn("could not look for a secret", "id", id, "err", err)
	}
	return ok
}

// Set stores secret under id, replacing what was there.
func (s *Store) Set(id, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.backend.set(id, secret); err != nil {
		return apperr.NewInternal(s.failed).WithDetail(err.Error())
	}
	return nil
}

// Forget removes the secret stored under id, if any.
func (s *Store) Forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.backend.remove(id); err != nil && !errors.Is(err, errNotFound) {
		slog.Warn("could not remove a secret", "id", id, "err", err)
	}
}

const desktopFailed = "The password could not be saved in the system password store."
