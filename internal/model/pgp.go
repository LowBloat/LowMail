package model

// PGPInfo is the OpenPGP state of a message in the reading pane.
type PGPInfo struct {
	// Encrypted (PGP/MIME or an inline block).
	Encrypted bool `json:"encrypted"`
	// Inline: a block in the text rather than PGP/MIME.
	Inline bool `json:"inline"`
	// Decryption is what happened to an encrypted message; nil when it was
	// only read for its headers (never decrypted there).
	Decryption *Decryption `json:"decryption"`
	// Keys of the account that can open it, when they are all locked.
	Keys      []string         `json:"keys"`
	Signature *SignatureStatus `json:"signature"`
	// Error is why decrypting failed.
	Error *string `json:"error,omitzero"`
}

// Decryption is the outcome of opening an encrypted message.
type Decryption string

const (
	Decrypted Decryption = "decrypted"
	// DecryptionLocked: one of the account's keys can open it once unlocked.
	DecryptionLocked Decryption = "locked"
	// DecryptionNoKey: encrypted for keys the account does not have.
	DecryptionNoKey Decryption = "noKey"
	// DecryptionFailed: broken or tampered with.
	DecryptionFailed Decryption = "failed"
)

// SignatureStatus is who signed a message and whether it checks out.
type SignatureStatus struct {
	State SignatureState `json:"state"`
	// Signer is the signing key's user id.
	Signer      *string `json:"signer"`
	Fingerprint *string `json:"fingerprint"`
	// KeyID is the issuer key id from the signature (upper-case hex).
	KeyID *string `json:"keyId"`
	// Source is where the signing key came from: own, import, attachment,
	// wkd or autocrypt.
	Source *string `json:"source"`
	// Created is when it was signed, in milliseconds.
	Created *int64 `json:"created"`
}

// SignatureState sums a signature up.
type SignatureState string

const (
	// SignatureVerified: good, by a key that names the sender's address.
	SignatureVerified SignatureState = "verified"
	// SignatureMismatch: good, by a known key for another address.
	SignatureMismatch SignatureState = "mismatch"
	// SignatureUnknownKey: signed by a key the account does not know.
	SignatureUnknownKey SignatureState = "unknownKey"
	// SignatureBad: it does not match the message.
	SignatureBad SignatureState = "bad"
)

// DraftPGP is the per-message choice in the editor.
type DraftPGP struct {
	Sign    bool `json:"sign"`
	Encrypt bool `json:"encrypt"`
}

// IsOff reports a message neither signed nor encrypted.
func (d DraftPGP) IsOff() bool { return !d.Sign && !d.Encrypt }
