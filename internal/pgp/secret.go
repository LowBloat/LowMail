package pgp

import (
	"errors"
	"slices"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// SecretKey is one of the user's own keys. As it is read its secret parts are
// locked by the passphrase; Unlock gives a copy that can sign and decrypt, for
// use in memory only. Neither changes after it was made.
type SecretKey struct {
	public  *PublicKey
	primary secretPart
	// subkeys are in the order of those in public.
	subkeys []secretPart
}

// Public is the public part of the key.
func (k *SecretKey) Public() *PublicKey { return k.public }

// String shows no key material.
func (k *SecretKey) String() string { return "SecretKey{" + k.public.Fingerprint() + "}" }

// GoString is String, for %#v.
func (k *SecretKey) GoString() string { return k.String() }

func (k *SecretKey) parts() []secretPart { return append([]secretPart{k.primary}, k.subkeys...) }

// each is a copy of the key with every secret part changed that is there: in an
// export without the primary key (GnuPG's --export-secret-subkeys) that one is
// a stub.
func (k *SecretKey) each(change func(secretPart) (secretPart, error)) (*SecretKey, error) {
	parts := k.parts()
	for i, part := range parts {
		if part.Dummy() {
			continue
		}
		changed, err := change(part)
		if err != nil {
			return nil, err
		}
		parts[i] = changed
	}
	return &SecretKey{public: k.public, primary: parts[0], subkeys: parts[1:]}, nil
}

// FullyLocked says whether every secret part is protected by a passphrase.
func (k *SecretKey) FullyLocked() bool {
	return !slices.ContainsFunc(k.parts(), func(p secretPart) bool { return !p.Encrypted && !p.Dummy() })
}

// Unlock is a copy of the key with its secret parts decrypted. A wrong
// passphrase is an apperr.Auth.
func (k *SecretKey) Unlock(passphrase string) (*SecretKey, error) {
	plain, err := k.each(func(p secretPart) (secretPart, error) { return p.unlock([]byte(passphrase)) })
	if err != nil {
		// What went wrong inside would only repeat it: the checksum of the
		// decrypted numbers does not match.
		return nil, apperr.New(apperr.Auth, "Wrong passphrase.").WithDetail("invalid input")
	}
	return plain, nil
}

// Lock is a copy of the key with the parts that were unprotected protected by
// a passphrase.
func (k *SecretKey) Lock(passphrase string) (*SecretKey, error) {
	locked, err := k.each(func(p secretPart) (secretPart, error) { return p.lock([]byte(passphrase)) })
	if err != nil {
		return nil, internal("The key could not be protected.", err)
	}
	return locked, nil
}

var errUnprotected = errors.New("it is not protected by a passphrase")

// Armor writes the key as text, passphrase-protected as it is. It refuses a
// key that is not: secret parts leave this package in no other way.
func (k *SecretKey) Armor() (string, error) {
	const message = "The key could not be written."
	if !k.FullyLocked() {
		return "", internal(message, errUnprotected)
	}
	data, err := writeKey(k.public, k.public.users, k.parts())
	if err != nil {
		return "", err
	}
	text, err := enarmor(typeSecret, data)
	if err != nil {
		return "", internal(message, err)
	}
	return text, nil
}

// signer is the part that signs messages: a subkey for it, else the primary
// key.
func (k *SecretKey) signer() (*packet.PrivateKey, error) {
	now := time.Now()
	for i, s := range k.public.subkeys {
		if b := s.binding(now); b != nil && b.FlagSign && s.key.PubKeyAlgo.CanSign() && !k.subkeys[i].Dummy() {
			return k.subkeys[i].PrivateKey, nil
		}
	}
	if k.primary.Dummy() || !k.primary.PubKeyAlgo.CanSign() {
		return nil, apperr.NewInvalid("This key cannot sign.")
	}
	return k.primary.PrivateKey, nil
}

// ReadSecretKey reads one secret key, armored.
func ReadSecretKey(armored string) (*SecretKey, error) {
	const (
		notFound = "No OpenPGP secret key was found. Paste the whole block, from BEGIN to END."
		notValid = "The key's signatures are not valid."
	)
	if len(armored) > maxKeyBytes {
		return nil, tooLarge()
	}
	var first error
	for rest := []byte(armored); ; {
		kind, data, after, err := dearmor(rest)
		if kind == typeSecret && err == nil {
			return readSecretKey(data, notFound, notValid)
		}
		if kind != "" && kind != typeSecret {
			err = errBlockType(kind)
		}
		if first == nil {
			first = err
		}
		if kind == "" {
			return nil, invalid(notFound, first)
		}
		rest = after
	}
}

func readSecretKey(data []byte, notFound, notValid string) (*SecretKey, error) {
	keys, err := splitKeys(data)
	if err != nil {
		return nil, invalid(notFound, err)
	}
	if len(keys) == 0 || keys[0][0].tag != tagSecretKey {
		return nil, invalid(notFound, errNoSecretParts)
	}
	_, key, err := readKey(keys[0], &effort{file: maxKeyEffort})
	if _, ok := errors.AsType[packetError](err); ok {
		return nil, invalid(notFound, err)
	}
	if err != nil {
		return nil, invalid(notValid, err)
	}
	if !slices.ContainsFunc(key.parts(), func(p secretPart) bool { return !p.Dummy() }) {
		return nil, invalid(notFound, errNoSecretParts)
	}
	return key, nil
}
