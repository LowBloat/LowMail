//go:build linux && !android

package secrets

import (
	"errors"

	"github.com/LowBloat/LowMail/internal/secrets/secretservice"
)

func newStore(service, _ string) *Store {
	return &Store{failed: desktopFailed, backend: linuxKeyring{secretservice.New(service)}}
}

type linuxKeyring struct{ *secretservice.Client }

func (k linuxKeyring) get(id string) (string, error) {
	secret, err := k.Get(id)
	if errors.Is(err, secretservice.ErrNotFound) {
		return "", errNotFound
	}
	return secret, err
}

func (k linuxKeyring) has(id string) (bool, error) { return k.Has(id) }
func (k linuxKeyring) set(id, secret string) error { return k.Set(id, secret) }
func (k linuxKeyring) remove(id string) error      { return k.Delete(id) }
