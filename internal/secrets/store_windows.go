package secrets

import (
	"encoding/binary"
	"errors"
	"unicode/utf16"

	"github.com/danieljoos/wincred"
)

// blobLimit is CRED_MAX_CREDENTIAL_BLOB_SIZE, in bytes.
const blobLimit = 5 * 512

func newStore(service, _ string) *Store {
	return &Store{failed: desktopFailed, backend: parts{
		backend: credentialManager(service),
		max:     blobLimit / 2,
		size:    utf16.RuneLen,
	}}
}

// credentialManager is the generic credentials of the user in the Windows
// Credential Manager, laid out as keyring did: the target is <id>.<service>,
// the user name is the id and the secret is UTF-16.
type credentialManager string

func (service credentialManager) target(id string) string { return id + "." + string(service) }

func (service credentialManager) get(id string) (string, error) {
	c, err := wincred.GetGenericCredential(service.target(id))
	if errors.Is(err, wincred.ErrElementNotFound) {
		return "", errNotFound
	}
	if err != nil {
		return "", err
	}
	if len(c.CredentialBlob)%2 != 0 {
		return "", errors.New("the credential is not UTF-16 text")
	}
	units := make([]uint16, len(c.CredentialBlob)/2)
	for i := range units {
		units[i] = binary.LittleEndian.Uint16(c.CredentialBlob[2*i:])
	}
	return string(utf16.Decode(units)), nil
}

func (service credentialManager) has(id string) (bool, error) {
	_, err := wincred.GetGenericCredential(service.target(id))
	if errors.Is(err, wincred.ErrElementNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (service credentialManager) set(id, secret string) error {
	c := wincred.NewGenericCredential(service.target(id))
	c.UserName = id
	c.Persist = wincred.PersistEnterprise
	for _, unit := range utf16.Encode([]rune(secret)) {
		c.CredentialBlob = binary.LittleEndian.AppendUint16(c.CredentialBlob, unit)
	}
	return c.Write()
}

func (service credentialManager) remove(id string) error {
	err := wincred.NewGenericCredential(service.target(id)).Delete()
	if errors.Is(err, wincred.ErrElementNotFound) {
		return nil
	}
	return err
}
