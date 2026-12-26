package pgp

import (
	"bytes"
	"crypto"
	_ "crypto/md5" // crypto.MD5, of old passphrases
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"

	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ProtonMail/go-crypto/openpgp/s2k"
)

// secretPart is the secret half of a key or subkey.
type secretPart struct {
	*packet.PrivateKey
	// old is the packet of a part protected in a way go-crypto does not know;
	// PrivateKey then has the public half only.
	old []byte
}

// readSecretPart reads a secret key packet.
func readSecretPart(c component) (secretPart, error) {
	key, err := parsePacket[*packet.PrivateKey](c.tag, c.body)
	if err != nil {
		return readOldProtection(c, err)
	}
	return secretPart{PrivateKey: key}, checkS2K(key)
}

// Serialize writes the packet, protected as it is.
func (p secretPart) Serialize(w io.Writer) error {
	if p.old == nil {
		return p.PrivateKey.Serialize(w)
	}
	tag := uint8(tagSecretKey)
	if p.IsSubkey {
		tag = tagSecretSubkey
	}
	return (&packet.OpaquePacket{Tag: tag, Contents: p.old}).Serialize(w)
}

func (p secretPart) unlock(passphrase []byte) (secretPart, error) {
	if p.old != nil {
		return p.unlockOld(passphrase)
	}
	key := *p.PrivateKey
	err := key.Decrypt(passphrase)
	return secretPart{PrivateKey: &key}, err
}

func (p secretPart) lock(passphrase []byte) (secretPart, error) {
	if p.Encrypted {
		return p, nil
	}
	c := config()
	// 16 MiB hashed for each try of a passphrase, in a form every OpenPGP
	// program reads.
	c.S2KConfig = &s2k.Config{S2KMode: s2k.IteratedSaltedS2K, Hash: crypto.SHA256, S2KCount: 16 << 20}
	key := *p.PrivateKey
	err := key.EncryptWithConfig(passphrase, c)
	return secretPart{PrivateKey: &key}, err
}

var errPassphraseCost = errors.New("trying a passphrase would take too much memory or time")

// checkS2K refuses a key whose passphrase takes an absurd amount of memory to
// try (Argon2 goes up to 2 TiB): that would take the whole program down. The
// first choice of RFC 9106, 2 GiB, is the most. The parameters are only in the
// key as it is written.
func checkS2K(key *packet.PrivateKey) error {
	const (
		s2kArgon2  = 4
		saltSize   = 16
		maxPasses  = 32
		maxThreads = 32
		maxMemory  = 21 // as a power of two, in KiB
		paramsSize = 1 + saltSize + 3
	)
	public, err := keyBody(&key.PublicKey)
	if err != nil {
		return err
	}
	all, err := keyBody(key)
	if err != nil {
		return err
	}
	rest := all[len(public):]
	if len(rest) < 1 || rest[0] != usageAEAD {
		return nil
	}
	// After the usage come the cipher and the mode, in version 6 with the
	// lengths of what follows around them.
	skip := 3
	if key.Version == 6 {
		skip = 5
	}
	if len(rest) < skip+paramsSize || rest[skip] != s2kArgon2 {
		return nil
	}
	costs := rest[skip+1+saltSize:]
	if passes, threads, memory := costs[0], costs[1], costs[2]; passes > maxPasses || threads > maxThreads || memory > maxMemory {
		return errPassphraseCost
	}
	return nil
}

// keyBody is what a key packet has inside.
func keyBody(key interface{ Serialize(io.Writer) error }) ([]byte, error) {
	var out bytes.Buffer
	if err := key.Serialize(&out); err != nil {
		return nil, err
	}
	p, err := packet.NewOpaqueReader(&out).Next()
	if err != nil {
		return nil, err
	}
	return p.Contents, nil
}

// How the secret part of a key packet is protected, after the public one. Other
// values than these are the cipher itself.
const (
	usageAEAD     = 253
	usageSHA1     = 254
	usageChecksum = 255
)

// oldProtection is what go-crypto refuses and older programs wrote: other
// ciphers and hashes, and no more than the MD5 of the passphrase as the key.
type oldProtection struct {
	usage  byte
	cipher byte
	// hash, salt and count make the key of the cipher from the passphrase.
	hash      crypto.Hash
	salt      []byte
	count     int
	encrypted []byte
}

// readOldProtection reads a secret key packet that go-crypto refused; failure
// is why.
func readOldProtection(c component, failure error) (secretPart, error) {
	tag := uint8(tagPublicKey)
	if c.tag == tagSecretSubkey {
		tag = tagPublicSubkey
	}
	public, err := parsePacket[*packet.PublicKey](tag, c.body)
	if err != nil {
		return secretPart{}, failure
	}
	p := secretPart{&packet.PrivateKey{PublicKey: *public, Encrypted: true}, c.body}
	if _, ok := p.protection(); !ok {
		return secretPart{}, failure
	}
	return p, nil
}

func (p secretPart) protection() (oldProtection, bool) {
	var none oldProtection
	public, err := keyBody(&p.PublicKey)
	if err != nil || p.Version != 4 || !bytes.HasPrefix(p.old, public) || len(p.old) == len(public) {
		return none, false
	}
	b := p.old[len(public):]
	o := oldProtection{usage: b[0], cipher: b[0], hash: crypto.MD5}
	b = b[1:]
	if o.usage == usageSHA1 || o.usage == usageChecksum {
		if len(b) < 3 {
			return none, false
		}
		o.cipher = b[0]
		mode, known := b[1], false
		if o.hash, known = s2kHashes[b[2]]; !known {
			return none, false
		}
		b = b[3:]
		const saltSize = 8
		if mode == 1 || mode == 3 {
			if len(b) < saltSize+1 {
				return none, false
			}
			o.salt, b = b[:saltSize], b[saltSize:]
		}
		if mode == 3 {
			o.count = (16 + int(b[0]&15)) << (b[0]>>4 + 6)
			b = b[1:]
		}
		if mode == 2 || mode > 3 {
			return none, false
		}
	}
	size := cipherKeySizes[o.cipher]
	if size == 0 {
		return none, false
	}
	o.encrypted = b
	return o, true
}

var s2kHashes = map[byte]crypto.Hash{
	1: crypto.MD5, hashSHA1: crypto.SHA1, hashRIPEMD160: crypto.RIPEMD160,
	8: crypto.SHA256, 9: crypto.SHA384, 10: crypto.SHA512, 11: crypto.SHA224,
}

// key makes the key of the cipher from the passphrase (RFC 9580 section 3.7).
func (o *oldProtection) key(passphrase []byte) []byte {
	size := cipherKeySizes[o.cipher]
	input := append(bytes.Clone(o.salt), passphrase...)
	var key []byte
	for round := 0; len(key) < size; round++ {
		h := o.hash.New()
		h.Write(make([]byte, round))
		h.Write(input)
		for left := o.count - len(input); left > 0 && len(input) > 0; left -= len(input) {
			h.Write(input[:min(left, len(input))])
		}
		key = h.Sum(key)
	}
	return key[:size]
}

var errChecksum = errors.New("the checksum of the key does not match")

func (p secretPart) unlockOld(passphrase []byte) (secretPart, error) {
	o, ok := p.protection()
	if !ok {
		return secretPart{}, errLocked
	}
	c, err := newCipher(o.cipher, o.key(passphrase))
	if err != nil {
		return secretPart{}, err
	}
	size := c.BlockSize()
	if len(o.encrypted) < size+sha1.Size {
		return secretPart{}, errChecksum
	}
	plain := decryptCFB(c, o.encrypted[:size], o.encrypted[size:])
	var numbers []byte
	if o.usage == usageSHA1 {
		numbers = plain[:len(plain)-sha1.Size]
		sum := sha1.Sum(numbers)
		if subtle.ConstantTimeCompare(sum[:], plain[len(numbers):]) != 1 {
			return secretPart{}, errChecksum
		}
	} else {
		numbers = plain[:len(plain)-2]
		if checksum(numbers) != binary.BigEndian.Uint16(plain[len(numbers):]) {
			return secretPart{}, errChecksum
		}
	}
	public, err := keyBody(&p.PublicKey)
	if err != nil {
		return secretPart{}, err
	}
	const unprotected = 0
	body := append(append(public, unprotected), numbers...)
	tag := uint8(tagSecretKey)
	if p.IsSubkey {
		tag = tagSecretSubkey
	}
	key, err := parsePacket[*packet.PrivateKey](tag, binary.BigEndian.AppendUint16(body, checksum(numbers)))
	return secretPart{PrivateKey: key}, err
}

// checksum is OpenPGP's plain sum of bytes.
func checksum(b []byte) (sum uint16) {
	for _, x := range b {
		sum += uint16(x)
	}
	return sum
}
