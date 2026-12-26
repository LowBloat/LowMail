package pgp

import (
	"bytes"
	"crypto"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"math/bits"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

// CheckPassphrase is the rule for the passphrase of new and imported keys.
func CheckPassphrase(passphrase string) error {
	if utf8.RuneCountInString(passphrase) < 8 {
		return apperr.NewInvalid("Use a passphrase of at least 8 characters.")
	}
	return nil
}

// Curve OIDs with their length, as key packets have them.
var (
	oidEd25519 = []byte("\x09\x2B\x06\x01\x04\x01\xDA\x47\x0F\x01")
	oidCv25519 = []byte("\x0A\x2B\x06\x01\x04\x01\x97\x55\x01\x05\x01")
)

// Generate makes a new key for "name <email>": an Ed25519 primary key to
// certify and sign, and a Cv25519 subkey to encrypt, in the version 4 formats
// that GnuPG 2.2 and every current program reads, locked by the passphrase.
func Generate(name, email, passphrase string) (*SecretKey, error) {
	if err := CheckPassphrase(passphrase); err != nil {
		return nil, err
	}
	if err := address.Validate(email); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '<' || r == '>' {
			return -1
		}
		return r
	}, name))
	id := "<" + strings.TrimSpace(email) + ">"
	if name != "" {
		id = name + " " + id
	}
	data, err := newKey(id, time.Now())
	if err != nil {
		return nil, internal("The key could not be created.", err)
	}
	// Reading it checks what was signed, as for anybody else's key.
	keys, err := splitKeys(data)
	if err != nil {
		return nil, internal("The key could not be created.", err)
	}
	_, key, err := readKey(keys[0], &effort{file: maxKeyEffort})
	if err != nil {
		return nil, internal("The key could not be created.", err)
	}
	return key.Lock(passphrase)
}

// newKey writes a new, unprotected secret key.
func newKey(userID string, now time.Time) ([]byte, error) {
	signPublic, sign, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	encrypt, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	// The old format has the scalar with the most significant byte first and
	// with the bits set that X25519 sets by itself.
	scalar := encrypt.Bytes()
	scalar[0] &= 248
	scalar[31] = scalar[31]&127 | 64
	slices.Reverse(scalar)

	primary, err := newKeyPacket(tagSecretKey, now, packet.PubKeyAlgoEdDSA, oidEd25519, signPublic, nil, sign.Seed())
	if err != nil {
		return nil, err
	}
	// How the shared secret becomes a key: SHA-256 and AES-128.
	kdf := []byte{3, 1, 8, 7}
	subkey, err := newKeyPacket(tagSecretSubkey, now, packet.PubKeyAlgoECDH, oidCv25519, encrypt.PublicKey().Bytes(), kdf, scalar)
	if err != nil {
		return nil, err
	}

	statement := func(kind packet.SignatureType) *packet.Signature {
		return &packet.Signature{
			Version: 4, SigType: kind, PubKeyAlgo: primary.PubKeyAlgo, Hash: crypto.SHA256,
			CreationTime: now, IssuerKeyId: &primary.KeyId, FlagsValid: true,
		}
	}
	isPrimary := true
	certification := statement(packet.SigTypePositiveCert)
	certification.IsPrimaryId = &isPrimary
	certification.FlagCertify, certification.FlagSign = true, true
	certification.SEIPDv1 = true
	certification.PreferredSymmetric = []byte{byte(packet.CipherAES256), byte(packet.CipherAES128)}
	certification.PreferredHash = []byte{8, 10} // SHA-256, SHA-512
	certification.PreferredCompression = []byte{byte(packet.CompressionNone)}
	if err := certification.SignUserId(userID, &primary.PublicKey, primary, config()); err != nil {
		return nil, err
	}
	binding := statement(packet.SigTypeSubkeyBinding)
	binding.FlagEncryptCommunications, binding.FlagEncryptStorage = true, true
	if err := binding.SignKey(&subkey.PublicKey, primary, config()); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	err = errors.Join(
		primary.Serialize(&out),
		writePacket(&out, tagUserID, []byte(userID)),
		certification.Serialize(&out),
		subkey.Serialize(&out),
		binding.Serialize(&out),
	)
	return out.Bytes(), err
}

// newKeyPacket makes an unprotected version 4 secret key on a curve. point is
// the public key in its native form.
func newKeyPacket(tag uint8, now time.Time, algorithm packet.PublicKeyAlgorithm, oid, point, kdf, secret []byte) (*packet.PrivateKey, error) {
	number := appendMPI(nil, secret)
	const unprotected = 0
	body := binary.BigEndian.AppendUint32([]byte{4}, uint32(now.Unix()))
	body = append(body, byte(algorithm))
	body = append(body, oid...)
	body = appendMPI(body, append([]byte{0x40}, point...))
	body = append(body, kdf...)
	body = append(body, unprotected)
	body = append(body, number...)
	return parsePacket[*packet.PrivateKey](tag, binary.BigEndian.AppendUint16(body, checksum(number)))
}

// appendMPI adds a number in OpenPGP's form: its length in bits, then its
// bytes without leading zeros.
func appendMPI(out, number []byte) []byte {
	for len(number) > 0 && number[0] == 0 {
		number = number[1:]
	}
	size := 0
	if len(number) > 0 {
		size = 8*(len(number)-1) + bits.Len8(number[0])
	}
	return append(binary.BigEndian.AppendUint16(out, uint16(size)), number...)
}
