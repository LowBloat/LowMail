package secrets

import (
	"errors"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/secrets/keychain"
)

func newStore(service, _ string) *Store {
	return &Store{failed: desktopFailed, backend: parts{
		backend: macKeychain{keychain.New(service)},
		max:     keychain.MaxSecret,
		size:    utf8.RuneLen,
	}}
}

type macKeychain struct{ *keychain.Keychain }

func (k macKeychain) get(id string) (string, error) {
	secret, err := k.Get(id)
	if errors.Is(err, keychain.ErrNotFound) {
		return "", errNotFound
	}
	return secret, err
}

func (k macKeychain) has(id string) (bool, error) { return k.Has(id) }
func (k macKeychain) set(id, secret string) error { return k.Set(id, secret) }
func (k macKeychain) remove(id string) error      { return k.Delete(id) }
