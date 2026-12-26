package pgp

import (
	"bytes"
	//lint:ignore SA1019 old keys still sign mail
	"crypto/dsa"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/ProtonMail/go-crypto/openpgp/elgamal"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

const (
	// maxKeyBytes: a key with photos is large, a key of several megabytes is
	// an attack.
	maxKeyBytes = 1024 * 1024
	// The numbers of a key say how long everything done with it takes. No
	// program makes longer ones.
	maxKeyBits      = 16384 // RSA and ElGamal
	maxDSABits      = 4096
	maxDSAOrderBits = 256
	// maxKeyEffort and maxFileEffort are for checking the signatures of a key
	// on itself, in the units of checkingEffort: about a second and ten. A key
	// comes with any message (Autocrypt), and a signature that takes long to
	// check is written in no time.
	maxKeyEffort  = 10_000
	maxFileEffort = 10 * maxKeyEffort
)

var (
	errNoKeys        = errors.New("empty input")
	errTooManySigs   = errors.New("the key has too many signatures")
	errKeyTooLong    = errors.New("the numbers of the key are too long")
	errNoBinding     = errors.New("nothing says that a subkey belongs to the key")
	errPacketOrder   = errors.New("the key does not begin with a key packet")
	errNoSecretParts = errors.New("the secret parts are not in the file")
)

// PublicKey is somebody's OpenPGP key: a primary key with user ids and
// subkeys. Only what the primary key itself signed is in it, and all of that
// was checked. Certifications by other people and photos are left out when it
// is read: nothing here uses them, and anybody can add them to a key.
type PublicKey struct {
	primary *packet.PublicKey
	// revocations of the whole key.
	revocations []*signature
	// direct signatures state facts about the key itself.
	direct  []*signature
	users   []user
	subkeys []subkey
}

type user struct {
	id string
	// signatures are certifications and their revocations.
	signatures []*signature
}

type subkey struct {
	key *packet.PublicKey
	// signatures are bindings and revocations.
	signatures []*signature
}

// newest is the last made of the signatures that match, nil for none.
func newest(signatures []*signature, match func(*signature) bool) *signature {
	var best *signature
	for _, s := range signatures {
		if match(s) && (best == nil || !s.CreationTime.Before(best.CreationTime)) {
			best = s
		}
	}
	return best
}

func isRevocation(s *signature) bool {
	switch s.SigType {
	case packet.SigTypeKeyRevocation, packet.SigTypeSubkeyRevocation, packet.SigTypeCertificationRevocation:
		return true
	}
	return false
}

func isStatement(s *signature) bool { return !isRevocation(s) }

// ends is when a key made at created stops being valid by the word of s; false
// for never.
func ends(created time.Time, s *signature) (time.Time, bool) {
	if s == nil || s.KeyLifetimeSecs == nil || *s.KeyLifetimeSecs == 0 {
		return time.Time{}, false
	}
	return created.Add(time.Duration(*s.KeyLifetimeSecs) * time.Second), true
}

// revoked: the owner took the user id back, and did not certify it again.
func (u *user) revoked() bool {
	revocation := newest(u.signatures, isRevocation)
	if revocation == nil {
		return false
	}
	certification := newest(u.signatures, isStatement)
	return certification == nil || !certification.CreationTime.After(revocation.CreationTime)
}

func (u *user) text() string { return strings.TrimSpace(strings.ToValidUTF8(u.id, "\uFFFD")) }

// binding is the signature that says what the subkey is for; nil when the
// subkey is not usable: revoked, or past its expiry.
func (s *subkey) binding(now time.Time) *signature {
	if slices.ContainsFunc(s.signatures, isRevocation) {
		return nil
	}
	b := newest(s.signatures, isStatement)
	if end, expires := ends(s.key.CreationTime, b); expires && !end.After(now) {
		return nil
	}
	return b
}

// signs says whether a signature made with the subkey counts as one by the
// owner of the key: it does when it is bound for that (verifyBinding).
func (s *subkey) signs() bool {
	return slices.ContainsFunc(s.signatures, func(b *signature) bool { return isStatement(b) && b.FlagSign })
}

func fingerprintHex(key *packet.PublicKey) string { return fmt.Sprintf("%X", key.Fingerprint) }

// Fingerprint in upper-case hex.
func (k *PublicKey) Fingerprint() string { return fingerprintHex(k.primary) }

// KeyIDs of the key and its subkeys, upper-case hex.
func (k *PublicKey) KeyIDs() []string {
	ids := []string{keyIDHex(k.primary.KeyId)}
	for _, s := range k.subkeys {
		ids = append(ids, keyIDHex(s.key.KeyId))
	}
	return ids
}

// addressOf is the e-mail address inside a user id ("Name <a@b>" or a bare
// address) in lower case, "" when there is none.
func addressOf(userID string) string {
	if a, b := strings.LastIndexByte(userID, '<'), strings.LastIndexByte(userID, '>'); a >= 0 && a < b {
		userID = userID[a+1 : b]
	}
	userID = strings.TrimSpace(userID)
	if !strings.Contains(userID, "@") || strings.ContainsFunc(userID, unicode.IsSpace) {
		return ""
	}
	return netx.LowerASCII(userID)
}

// Emails are the addresses the key names, in lower case, sorted and without
// repeats. A user id that was revoked names nobody.
func (k *PublicKey) Emails() []string {
	emails := []string{}
	for _, u := range k.users {
		if address := addressOf(u.text()); address != "" && !u.revoked() {
			emails = append(emails, address)
		}
	}
	slices.Sort(emails)
	return slices.Compact(emails)
}

// Names says whether the key names an address in one of its user ids.
func (k *PublicKey) Names(email string) bool {
	return slices.Contains(k.Emails(), netx.LowerASCII(strings.TrimSpace(email)))
}

// UserID is the user id to show: the primary one, else the first; "" for a key
// without any.
func (k *PublicKey) UserID() string {
	first := ""
	for _, u := range k.users {
		if u.revoked() {
			continue
		}
		if slices.ContainsFunc(u.signatures, func(s *signature) bool { return s.IsPrimaryId != nil && *s.IsPrimaryId }) {
			return u.text()
		}
		if first == "" {
			first = u.text()
		}
	}
	return first
}

// statement is the newest self-signature about the key as a whole: when it
// expires and what it is for.
func (k *PublicKey) statement() *signature {
	all := slices.Clone(k.direct)
	for _, u := range k.users {
		all = append(all, u.signatures...)
	}
	return newest(all, isStatement)
}

// usable: neither revoked nor expired.
func (k *PublicKey) usable(now time.Time) bool {
	end, expires := ends(k.primary.CreationTime, k.statement())
	return len(k.revocations) == 0 && (!expires || end.After(now))
}

// encryptionKeys are the keys messages to this one are encrypted for: the
// usable subkeys for encryption, else the primary key when it can encrypt (old
// RSA keys); none when the whole key is expired or revoked.
func (k *PublicKey) encryptionKeys() []*packet.PublicKey {
	now := time.Now()
	if !k.usable(now) {
		return nil
	}
	encrypts := func(key *packet.PublicKey, s *signature) bool {
		return key.PubKeyAlgo.CanEncrypt() &&
			(s == nil || !s.FlagsValid || s.FlagEncryptCommunications || s.FlagEncryptStorage)
	}
	var keys []*packet.PublicKey
	for _, s := range k.subkeys {
		if b := s.binding(now); b != nil && encrypts(s.key, b) {
			keys = append(keys, s.key)
		}
	}
	if len(keys) == 0 && encrypts(k.primary, k.statement()) {
		keys = append(keys, k.primary)
	}
	return keys
}

// CanEncrypt says whether messages can be encrypted to this key.
func (k *PublicKey) CanEncrypt() bool { return len(k.encryptionKeys()) > 0 }

// signingKeys are the keys that may have made a signature with this key id.
func (k *PublicKey) signingKeys(id string) []*packet.PublicKey {
	var keys []*packet.PublicKey
	if keyIDHex(k.primary.KeyId) == id {
		keys = append(keys, k.primary)
	}
	for _, s := range k.subkeys {
		if keyIDHex(s.key.KeyId) == id && s.signs() {
			keys = append(keys, s.key)
		}
	}
	return keys
}

// KeyFacts is what the interface shows about a key.
type KeyFacts struct {
	Fingerprint string   `json:"fingerprint"`
	UserID      string   `json:"userId"`
	Emails      []string `json:"emails"`
	// Created and Expires are in milliseconds since the epoch.
	Created    int64  `json:"created"`
	Expires    *int64 `json:"expires"`
	Algorithm  string `json:"algorithm"`
	CanEncrypt bool   `json:"canEncrypt"`
}

// Facts sums the key up.
func (k *PublicKey) Facts() KeyFacts {
	facts := KeyFacts{
		Fingerprint: k.Fingerprint(),
		UserID:      k.UserID(),
		Emails:      k.Emails(),
		Created:     k.primary.CreationTime.UnixMilli(),
		Algorithm:   algorithmName(k.primary),
		CanEncrypt:  k.CanEncrypt(),
	}
	if end, expires := ends(k.primary.CreationTime, k.statement()); expires {
		ms := end.UnixMilli()
		facts.Expires = &ms
	}
	return facts
}

func algorithmName(key *packet.PublicKey) string {
	switch key.PubKeyAlgo {
	case packet.PubKeyAlgoEdDSA, packet.PubKeyAlgoEd25519, packet.PubKeyAlgoEd448:
		if curve, err := key.Curve(); err == nil && curve == packet.Curve448 {
			return "Ed448"
		}
		return "Ed25519"
	case packet.PubKeyAlgoRSA, packet.PubKeyAlgoRSASignOnly, packet.PubKeyAlgoRSAEncryptOnly:
		return "RSA"
	case packet.PubKeyAlgoECDSA:
		return "ECDSA"
	case packet.PubKeyAlgoDSA:
		return "DSA"
	case packet.PubKeyAlgoMldsa65Ed25519, packet.PubKeyAlgoMldsa87Ed448:
		return "ML-DSA"
	case packet.PubKeyAlgoSlhdsaShake128s, packet.PubKeyAlgoSlhdsaShake128f, packet.PubKeyAlgoSlhdsaShake256s:
		return "SLH-DSA"
	}
	return fmt.Sprintf("OpenPGP %d", key.PubKeyAlgo)
}

// Armor writes the key as text.
func (k *PublicKey) Armor() (string, error) {
	data, err := k.bytes(k.users)
	if err != nil {
		return "", err
	}
	text, err := enarmor(typePublic, data)
	if err != nil {
		return "", internal("The key could not be written.", err)
	}
	return text, nil
}

// Minimal is the key in binary form for the Autocrypt header of mail from
// email: with only the user ids naming it, when there are any.
func (k *PublicKey) Minimal(email string) ([]byte, error) {
	email = netx.LowerASCII(email)
	users := slices.DeleteFunc(slices.Clone(k.users), func(u user) bool {
		return u.revoked() || addressOf(u.text()) != email
	})
	if len(users) == 0 {
		users = k.users
	}
	return k.bytes(users)
}

func (k *PublicKey) bytes(users []user) ([]byte, error) {
	keys := []*packet.PublicKey{k.primary}
	for _, s := range k.subkeys {
		keys = append(keys, s.key)
	}
	return writeKey(k, users, keys)
}

// writeKey writes a transferable key: its key packets, which are the public or
// the secret ones, among the user ids and signatures of k.
func writeKey[P interface{ Serialize(io.Writer) error }](k *PublicKey, users []user, keys []P) ([]byte, error) {
	var out bytes.Buffer
	var failed error
	sign := func(groups ...[]*signature) {
		for _, s := range slices.Concat(groups...) {
			failed = errors.Join(failed, writePacket(&out, tagSignature, s.body))
		}
	}
	failed = errors.Join(failed, keys[0].Serialize(&out))
	sign(k.revocations, k.direct)
	for _, u := range users {
		failed = errors.Join(failed, writePacket(&out, tagUserID, []byte(u.id)))
		sign(u.signatures)
	}
	for i, s := range k.subkeys {
		failed = errors.Join(failed, keys[i+1].Serialize(&out))
		sign(s.signatures)
	}
	if failed != nil {
		return nil, internal("The key could not be written.", failed)
	}
	return out.Bytes(), nil
}

// component is a packet of a key with the signatures that follow it.
type component struct {
	tag        uint8
	body       []byte
	signatures [][]byte
}

// splitKeys takes binary data with one or more keys apart.
func splitKeys(data []byte) ([][]component, error) {
	var keys [][]component
	for r := packet.NewOpaqueReader(bytes.NewReader(data)); ; {
		p, err := r.Next()
		if err == io.EOF {
			return keys, nil
		}
		if err != nil {
			return keys, err
		}
		last := len(keys) - 1
		switch p.Tag {
		case tagPublicKey, tagSecretKey:
			keys = append(keys, []component{{tag: p.Tag, body: p.Contents}})
		case tagUserID, tagAttribute, tagPublicSubkey, tagSecretSubkey:
			if last < 0 {
				return nil, errPacketOrder
			}
			keys[last] = append(keys[last], component{tag: p.Tag, body: p.Contents})
		case tagSignature:
			if last < 0 {
				return nil, errPacketOrder
			}
			c := &keys[last][len(keys[last])-1]
			c.signatures = append(c.signatures, p.Contents)
		}
	}
}

// checkingEffort is about how long it takes to check a signature by a key, in
// tenths of a millisecond.
func checkingEffort(key *packet.PublicKey) int {
	switch public := key.PublicKey.(type) {
	case *rsa.PublicKey:
		bits := public.N.BitLen()
		return 1 + bits*bits>>21
	case *dsa.PublicKey:
		bits := public.P.BitLen()
		return 1 + bits*bits>>18
	}
	switch key.PubKeyAlgo {
	case packet.PubKeyAlgoECDSA:
		curve, _ := key.Curve()
		switch curve {
		case packet.CurveNistP256:
			return 1
		case packet.CurveNistP384:
			return 15
		case packet.CurveNistP521:
			return 40
		}
		// Go has no fast code for the other curves.
		return 250
	case packet.PubKeyAlgoSlhdsaShake128s, packet.PubKeyAlgoSlhdsaShake128f, packet.PubKeyAlgoSlhdsaShake256s:
		return 50
	}
	return 2
}

// effort is what may still be spent on checking signatures.
type effort struct{ file, key int }

func (e *effort) spend(key *packet.PublicKey) error {
	n := checkingEffort(key)
	e.file -= n
	e.key -= n
	if e.file < 0 || e.key < 0 {
		return errTooManySigs
	}
	return nil
}

// check is how each type of signature on a component is verified.
type check map[packet.SignatureType]func(*signature) error

// reader reads the components of one key.
type reader struct {
	primary *packet.PublicKey
	left    *effort
}

// own reads the signatures on a component and keeps those the key made itself.
// One that says so and is not makes the whole key wrong; what others signed,
// or cannot be read, is left out.
func (r *reader) own(bodies [][]byte, checks check) ([]*signature, error) {
	var out []*signature
	for _, body := range bodies {
		s, err := readSignature(body)
		if err != nil || checks[s.SigType] == nil {
			continue
		}
		unsigned := s.IssuerKeyId == nil && s.IssuerFingerprint == nil
		if !unsigned && !s.CheckKeyIdOrFingerprint(r.primary) {
			continue
		}
		if err := r.left.spend(r.primary); err != nil {
			return nil, err
		}
		if err := checks[s.SigType](s); err == nil {
			out = append(out, s)
		} else if !unsigned {
			return nil, err
		}
	}
	return out, nil
}

// packetError is why a packet with a key could not be read, unlike what is
// wrong with the signatures.
type packetError struct{ error }

// readKey puts a key together. secret is nil for a public key.
func readKey(parts []component, left *effort) (*PublicKey, *SecretKey, error) {
	primary, secretPrimary, err := readKeyPacket(parts[0])
	if err != nil {
		return nil, nil, packetError{err}
	}
	left.key = maxKeyEffort
	r := reader{primary: primary, left: left}
	k := &PublicKey{primary: primary}
	var secret *SecretKey
	if secretPrimary != nil {
		secret = &SecretKey{public: k, primary: *secretPrimary}
	}
	own, err := r.own(parts[0].signatures, check{
		packet.SigTypeDirectSignature: func(s *signature) error { return s.verifyKeys(primary, primary) },
		packet.SigTypeKeyRevocation:   func(s *signature) error { return s.verifyKeys(primary, primary) },
	})
	if err != nil {
		return nil, nil, err
	}
	for _, s := range own {
		if isRevocation(s) {
			k.revocations = append(k.revocations, s)
		} else {
			k.direct = append(k.direct, s)
		}
	}
	for _, part := range parts[1:] {
		switch part.tag {
		case tagUserID:
			certifies := func(s *signature) error { return s.verifyUserID(part.body, primary) }
			own, err := r.own(part.signatures, check{
				packet.SigTypeGenericCert:             certifies,
				packet.SigTypePersonaCert:             certifies,
				packet.SigTypeCasualCert:              certifies,
				packet.SigTypePositiveCert:            certifies,
				packet.SigTypeCertificationRevocation: certifies,
			})
			if err != nil {
				return nil, nil, err
			}
			if len(own) > 0 {
				k.users = append(k.users, user{id: string(part.body), signatures: own})
			}
		case tagPublicSubkey, tagSecretSubkey:
			key, secretKey, err := readKeyPacket(part)
			if err != nil {
				// Correspondents may have subkeys of a kind that is not known
				// here; of one's own key nothing may go missing in silence.
				if secret != nil {
					return nil, nil, packetError{err}
				}
				continue
			}
			own, err := r.own(part.signatures, check{
				packet.SigTypeSubkeyBinding: func(s *signature) error {
					if s.FlagSign {
						if err := left.spend(key); err != nil {
							return err
						}
					}
					return s.verifyBinding(primary, key)
				},
				packet.SigTypeSubkeyRevocation: func(s *signature) error { return s.verifyKeys(primary, primary, key) },
			})
			if err != nil {
				return nil, nil, err
			}
			if len(own) == 0 {
				if secret != nil {
					return nil, nil, errNoBinding
				}
				continue
			}
			if (secret == nil) != (secretKey == nil) {
				return nil, nil, errPacketOrder
			}
			k.subkeys = append(k.subkeys, subkey{key: key, signatures: own})
			if secret != nil {
				secret.subkeys = append(secret.subkeys, *secretKey)
			}
		}
	}
	return k, secret, nil
}

// readKeyPacket reads a public or secret key packet; secret is nil for a
// public one. The public part is a copy, so that keeping it does not keep the
// secret one in memory.
func readKeyPacket(c component) (*packet.PublicKey, *secretPart, error) {
	key, err := parsePacket[*packet.PublicKey](publicTag(c.tag), c.body)
	if err != nil {
		return nil, nil, err
	}
	// Before the secret half, which is checked against these numbers.
	if !fits(key) {
		return nil, nil, errKeyTooLong
	}
	if c.tag == publicTag(c.tag) {
		return key, nil, nil
	}
	secret, err := readSecretPart(c)
	if err != nil {
		return nil, nil, err
	}
	public := secret.PublicKey
	return &public, &secret, nil
}

// fits says that the numbers of a key have a length that somebody uses.
func fits(key *packet.PublicKey) bool {
	switch public := key.PublicKey.(type) {
	case *rsa.PublicKey:
		return public.N.BitLen() <= maxKeyBits
	case *elgamal.PublicKey:
		return public.P.BitLen() <= maxKeyBits
	case *dsa.PublicKey:
		return public.P.BitLen() <= maxDSABits && public.Q.BitLen() <= maxDSAOrderBits
	}
	return true
}

func tooLarge() error { return apperr.New(apperr.TooLarge, "The key file is too large.") }

// ReadPublicKeys reads every public key in data, armored or binary; a secret
// key is read as its public part. Keys whose own signatures do not check out
// are left out.
func ReadPublicKeys(data []byte) ([]*PublicKey, error) {
	keys := []*PublicKey{}
	err := eachPublicKey(data, maxFileEffort, func(key *PublicKey) bool {
		keys = append(keys, key)
		return true
	})
	if err != nil && len(keys) == 0 {
		return nil, err
	}
	return keys, nil
}

// ReadPublicKey reads the first public key in data, like ReadPublicKeys.
func ReadPublicKey(data []byte) (*PublicKey, error) {
	var first *PublicKey
	err := eachPublicKey(data, maxKeyEffort, func(key *PublicKey) bool {
		first = key
		return false
	})
	switch {
	case first != nil:
		return first, nil
	case err != nil:
		return nil, err
	}
	return nil, apperr.NewInvalid("No OpenPGP public key was found.")
}

// eachPublicKey gives the public keys in data to yield, until it is false. The
// error is what is wrong with data after them.
func eachPublicKey(data []byte, most int, yield func(*PublicKey) bool) error {
	const message = "The key could not be read."
	if len(data) > maxKeyBytes {
		return tooLarge()
	}
	if len(data) == 0 {
		return invalid(message, errNoKeys)
	}
	blocks, err := keyBlocks(data)
	if err != nil {
		return invalid(message, err)
	}
	left := effort{file: most}
	var failed error
	for _, block := range blocks {
		split, err := splitKeys(block)
		for _, parts := range split {
			for i := range parts {
				parts[i].tag = publicTag(parts[i].tag)
			}
			if key, _, err := readKey(parts, &left); err == nil && !yield(key) {
				return nil
			}
		}
		if err != nil && failed == nil {
			failed = invalid(message, err)
		}
	}
	return failed
}

// publicTag is for reading a secret key as its public part, which begins the
// packet: nobody asked for the rest, and checking the numbers of an unprotected
// one takes long.
func publicTag(tag uint8) uint8 {
	switch tag {
	case tagSecretKey:
		return tagPublicKey
	case tagSecretSubkey:
		return tagPublicSubkey
	}
	return tag
}

// keyBlocks gives the binary data of the armored keys in a file, or the file
// itself when it is binary. A damaged block with public keys is left out.
func keyBlocks(data []byte) ([][]byte, error) {
	if data[0]&0x80 != 0 && !bytes.Contains(data, []byte("-----BEGIN PGP ")) {
		return [][]byte{data}, nil
	}
	var blocks [][]byte
	var failed error
	seen := false
	for {
		kind, block, rest, err := dearmor(data)
		switch {
		case err == errNoArmor && !seen && failed == nil:
			return nil, err
		case err == errNoArmor && !seen:
			return nil, failed
		case err == errNoArmor:
			return blocks, nil
		case kind == typeSecret && err != nil:
			return nil, err
		case kind == typeSecret || kind == typePublic:
			seen = true
			if err == nil {
				blocks = append(blocks, block)
			}
		case failed == nil:
			failed = errBlockType(kind)
		}
		data = rest
	}
}
