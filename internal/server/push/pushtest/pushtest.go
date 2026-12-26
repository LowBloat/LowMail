// Package pushtest is the browser's side of Web Push, for tests: the keys of
// a subscription and the decryption of what the server sends to it.
package pushtest

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"slices"
)

var errInvalid = errors.New("the push cannot be decrypted")

// Browser is one browser's subscription keys.
type Browser struct {
	Private *ecdh.PrivateKey
	Auth    []byte
}

// NewBrowser makes keys as a browser that subscribes does.
func NewBrowser() Browser {
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	return Browser{private, auth}
}

// P256DH is the subscription's keys.p256dh.
func (b Browser) P256DH() string {
	return base64.RawURLEncoding.EncodeToString(b.Private.PublicKey().Bytes())
}

// AuthKey is the subscription's keys.auth.
func (b Browser) AuthKey() string { return base64.RawURLEncoding.EncodeToString(b.Auth) }

// Decrypt reads the body of a push (RFC 8291, one aes128gcm record).
func (b Browser) Decrypt(message []byte) ([]byte, error) {
	const header = 16 + 4 + 1
	if len(message) < header || len(message) < header+int(message[header-1]) {
		return nil, errInvalid
	}
	salt, keyID := message[:16], message[header:header+int(message[header-1])]
	record := message[header+len(keyID):]
	server, err := ecdh.P256().NewPublicKey(keyID)
	if err != nil {
		return nil, errInvalid
	}
	shared, err := b.Private.ECDH(server)
	if err != nil {
		return nil, errInvalid
	}
	derive := func(secret, salt []byte, info string, n int) []byte {
		out, err := hkdf.Key(sha256.New, secret, salt, info, n)
		if err != nil {
			panic(err)
		}
		return out
	}
	info := slices.Concat([]byte("WebPush: info\x00"), b.Private.PublicKey().Bytes(), keyID)
	ikm := derive(shared, b.Auth, string(info), 32)
	block, err := aes.NewCipher(derive(ikm, salt, "Content-Encoding: aes128gcm\x00", 16))
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, derive(ikm, salt, "Content-Encoding: nonce\x00", 12), record, nil)
	if err != nil {
		return nil, errInvalid
	}
	// The padding: a delimiter (2 in the last record), then zeros.
	end := len(plain) - 1
	for end >= 0 && plain[end] == 0 {
		end--
	}
	if end < 0 || plain[end] != 2 {
		return nil, errInvalid
	}
	return plain[:end], nil
}
