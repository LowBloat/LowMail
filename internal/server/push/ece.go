package push

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"
)

// Message encryption for Web Push (RFC 8291): one aes128gcm record (RFC
// 8188) keyed from an ECDH agreement between a fresh P-256 key of the server
// and the browser's subscription key, mixed with the subscription's
// authentication secret.

const (
	// recordSize is written in the header. The message is one record, so any
	// value larger than it works; 4096 is what RFC 8291 uses.
	recordSize = 4096
	// maxPlaintext fits one record with its tag and padding delimiter. Push
	// services accept at least 4096 bytes of body, header included.
	maxPlaintext  = 3800
	authSecretLen = 16
	saltLen       = 16
)

var (
	errBadKey  = errors.New("the subscription's keys are not valid")
	errTooLong = errors.New("the message is too long for a push")
)

// contentKeys are the content key and nonce of a record (RFC 8291 section
// 3.4, RFC 8188 section 2.2). uaPublic is the browser's key, asPublic the
// server's.
func contentKeys(ecdhSecret, authSecret, uaPublic, asPublic, salt []byte) (key, nonce []byte, err error) {
	info := slices.Concat([]byte("WebPush: info\x00"), uaPublic, asPublic)
	ikm, err := hkdf.Key(sha256.New, ecdhSecret, authSecret, string(info), 32)
	if err != nil {
		return nil, nil, err
	}
	if key, err = hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	nonce, err = hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	return key, nonce, err
}

// encrypt encrypts plaintext for a subscription with a fresh server key and
// salt.
func encrypt(plaintext, uaPublic, authSecret []byte) ([]byte, error) {
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, saltLen)
	rand.Read(salt)
	return encryptWith(plaintext, uaPublic, authSecret, private, salt)
}

// encryptWith encrypts with a given server key and salt.
func encryptWith(plaintext, uaPublic, authSecret []byte, private *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > maxPlaintext {
		return nil, errTooLong
	}
	browser, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil || len(authSecret) != authSecretLen {
		return nil, errBadKey
	}
	secret, err := private.ECDH(browser)
	if err != nil {
		return nil, errBadKey
	}
	asPublic := private.PublicKey().Bytes()
	key, nonce, err := contentKeys(secret, authSecret, uaPublic, asPublic, salt)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := slices.Clone(salt)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	// The last (and only) record ends with the delimiter 2 and no padding.
	return gcm.Seal(out, nonce, append(slices.Clone(plaintext), 2), nil), nil
}

// validPublicKey reports a P-256 public key a message can be encrypted for:
// an uncompressed point on the curve.
func validPublicKey(key []byte) bool {
	_, err := ecdh.P256().NewPublicKey(key)
	return err == nil
}
