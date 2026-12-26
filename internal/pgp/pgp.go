// Package pgp is OpenPGP for mail: PGP/MIME (RFC 3156) and inline messages,
// Autocrypt Level 1, Web Key Directory lookups and the keys themselves, on
// ProtonMail's go-crypto.
//
// Secret keys are stored only as OpenPGP exports them, protected by their
// passphrase (S2K). Unlocking gives a copy that is kept in memory, in the
// account's Keyring, until it is locked again: by the user, after the
// auto-lock time without use, or when the account closes. Passphrases are
// never stored, and neither they nor keys are in errors. Decrypted mail is
// for showing only: the local copy keeps the encrypted message as fetched.
package pgp

import (
	"cmp"
	"encoding/json/v2"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// Purpose is which copy of an outgoing message is being made.
type Purpose int

const (
	// PurposeSend is the copy handed to the SMTP server.
	PurposeSend Purpose = iota
	// PurposeSentCopy is the copy kept in Sent.
	PurposeSentCopy
	// PurposeDraft is a draft saved in Drafts: encrypted to the sender only,
	// never signed.
	PurposeDraft
)

// Settings are what the user chose for OpenPGP.
type Settings struct {
	// SignAll: new messages start signed.
	SignAll bool `json:"signAll"`
	// Autocrypt: outgoing mail carries the Autocrypt header with the sender's
	// key.
	Autocrypt bool `json:"autocrypt"`
	// PreferEncrypt is Autocrypt's prefer-encrypt=mutual: encryption starts on
	// when every recipient prefers it too.
	PreferEncrypt bool `json:"preferEncrypt"`
	// AutoLockMinutes without use before an unlocked key is locked; 0 keeps it
	// until the account closes.
	AutoLockMinutes uint32 `json:"autoLockMinutes"`
}

// DefaultSettings are the settings of an account that never changed them.
func DefaultSettings() Settings { return Settings{Autocrypt: true, AutoLockMinutes: 15} }

// UnmarshalJSON gives the settings that are missing, or null, their default: 0
// minutes would never lock a key.
func (s *Settings) UnmarshalJSON(b []byte) error {
	var v struct {
		SignAll         *bool   `json:"signAll"`
		Autocrypt       *bool   `json:"autocrypt"`
		PreferEncrypt   *bool   `json:"preferEncrypt"`
		AutoLockMinutes *uint32 `json:"autoLockMinutes"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	d := DefaultSettings()
	*s = Settings{
		SignAll:         *cmp.Or(v.SignAll, &d.SignAll),
		Autocrypt:       *cmp.Or(v.Autocrypt, &d.Autocrypt),
		PreferEncrypt:   *cmp.Or(v.PreferEncrypt, &d.PreferEncrypt),
		AutoLockMinutes: *cmp.Or(v.AutoLockMinutes, &d.AutoLockMinutes),
	}
	return nil
}

// config is for what LowMail writes. The salt notation go-crypto adds to
// signatures by default would only tell which program made them.
func config() *packet.Config {
	noSalt := false
	return &packet.Config{
		DefaultCipher:                         packet.CipherAES256,
		NonDeterministicSignaturesViaNotation: &noSalt,
	}
}

func invalid(message string, cause error) error {
	return apperr.NewInvalid(message).WithDetail(cause.Error())
}

func internal(message string, cause error) error {
	return apperr.NewInternal(message).WithDetail(cause.Error())
}
