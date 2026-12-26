package pgp

import (
	"bytes"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/ProtonMail/go-crypto/openpgp/ecdh"
	"github.com/ProtonMail/go-crypto/openpgp/elgamal"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
)

const (
	// maxPlaintext: decrypted messages larger than this are refused
	// (compression bombs).
	maxPlaintext = 64 * 1024 * 1024
	// maxExpanded leaves room for what is around the text in a compressed
	// packet.
	maxExpanded = maxPlaintext + 1024*1024
	// maxLayers of compression inside each other.
	maxLayers = 4
	// maxKeyTries and maxDataTries bound the work on a message that names (or
	// hides) thousands of recipients: session keys to decrypt, and session
	// keys to decrypt all of the data with.
	maxKeyTries  = 2000
	maxDataTries = 8
)

var (
	errNotEncrypted  = errors.New("not an encrypted message")
	errPartMissing   = errors.New("the encrypted part is missing")
	errMissingKey    = errors.New("missing key")
	errTooLarge      = errors.New("the decrypted message is too large")
	errNoIntegrity   = errors.New("the message has no integrity protection")
	errNoMessage     = errors.New("no valid OpenPGP message found")
	errTrailing      = errors.New("unexpected trailing packet found")
	errTooManyLayers = errors.New("too many layers of compression")
)

// decryption is what came out of an encrypted message.
type decryption struct {
	state model.Decryption
	// plaintext and signature, when it was decrypted.
	plaintext []byte
	signature *model.SignatureStatus
	// locked are the fingerprints of our keys that can open it.
	locked []string
	// failure is why it could not be decrypted.
	failure error
}

func failed(err error) decryption {
	return decryption{state: model.DecryptionFailed, failure: err}
}

// envelope is an encrypted message: the session key, encrypted to each
// recipient, and the data encrypted with it.
type envelope struct {
	recipients []recipient
	data       *packet.OpaquePacket
}

type recipient struct {
	// keyID, all zeros for a hidden recipient.
	keyID string
	body  []byte
	key   *packet.EncryptedKey
}

const hiddenRecipient = "0000000000000000"

func readEnvelope(data []byte) (envelope, error) {
	var out envelope
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("-----BEGIN")) {
		kind, block, _, err := dearmor(data)
		if err != nil {
			return out, err
		}
		// "PGP MESSAGE, PART 1/1" is from very old programs.
		if !strings.HasPrefix(kind, typeMessage) {
			return out, errBlockType(kind)
		}
		data = block
	}
	for r := packet.NewOpaqueReader(bytes.NewReader(data)); ; {
		p, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return out, err
		}
		if out.data != nil && p.Tag < firstPrivateTag && p.Tag != tagPadding && p.Tag != tagMarker {
			return out, errTrailing
		}
		switch p.Tag {
		case tagSessionKey:
			// One of a kind that is not known here is not for us.
			key, err := parsePacket[*packet.EncryptedKey](tagSessionKey, p.Contents)
			if err == nil {
				out.recipients = append(out.recipients, recipient{keyIDHex(key.KeyId), p.Contents, key})
			}
		case tagEncrypted, tagEncryptedMDC, tagEncryptedGnuPG:
			out.data = p
		case tagLiteral, tagCompressed, tagSignature, tagOnePass:
			return out, errNotEncrypted
		}
	}
	if out.data == nil {
		return out, errNoMessage
	}
	return out, nil
}

// decrypt opens an OpenPGP message, armored or binary, with the account's
// keys, and checks the signature inside it.
func decrypt(data []byte, known *Context, from string) decryption {
	message, err := readEnvelope(data)
	if err != nil {
		return failed(err)
	}
	var locked []string
	var usable []*SecretKey
	for _, own := range known.Own {
		if !slices.ContainsFunc(message.recipients, func(r recipient) bool {
			return r.keyID == hiddenRecipient || slices.Contains(own.KeyIDs, r.keyID)
		}) {
			continue
		}
		if own.Unlocked != nil {
			usable = append(usable, own.Unlocked)
		} else {
			locked = append(locked, own.Fingerprint)
		}
	}
	if len(usable) == 0 && len(locked) == 0 {
		return decryption{state: model.DecryptionNoKey}
	}
	plain, err := message.open(usable)
	if err == errMissingKey && len(locked) > 0 {
		// A hidden recipient may be any of them.
		return decryption{state: model.DecryptionLocked, locked: locked}
	}
	if err != nil {
		return failed(err)
	}
	inside, err := readContent(plain, 0)
	if err != nil {
		return failed(err)
	}
	return decryption{
		state:     model.Decrypted,
		plaintext: inside.data,
		signature: known.judge(inside.signatures, inside.data, from),
	}
}

// open decrypts the message with the first key that does. What comes back was
// checked to be whole and unchanged.
func (e *envelope) open(keys []*SecretKey) ([]byte, error) {
	if e.data.Tag == tagEncrypted && len(keys) > 0 {
		// Without a check whether it was changed on its way, showing it could
		// give its text away (EFAIL).
		return nil, errNoIntegrity
	}
	reason := errMissingKey
	keyTries, dataTries := 0, 0
	for _, r := range e.recipients {
		for _, key := range keys {
			for _, part := range key.parts() {
				if r.keyID != hiddenRecipient && r.keyID != keyIDHex(part.KeyId) {
					continue
				}
				if keyTries++; keyTries > maxKeyTries || dataTries == maxDataTries {
					return nil, reason
				}
				cipher, session, err := r.sessionKey(part.PrivateKey)
				if err != nil {
					continue
				}
				dataTries++
				plain, err := openData(e.data, cipher, session)
				if err == nil {
					return plain, nil
				}
				reason = err
			}
		}
	}
	return nil, reason
}

// openData decrypts the data of a message. Nothing is given back before all of
// it was checked.
func openData(p *packet.OpaquePacket, cipher uint8, session []byte) ([]byte, error) {
	if p.Tag == tagEncryptedMDC && len(p.Contents) > 0 && p.Contents[0] == 1 {
		return openMDC(cipher, session, p.Contents[1:])
	}
	var data packet.EncryptedDataPacket
	parsed, err := p.Parse()
	if err != nil {
		return nil, err
	}
	switch parsed := parsed.(type) {
	case *packet.SymmetricallyEncrypted:
		data = parsed
	case *packet.AEADEncrypted:
		// GnuPG 2.3 and later use this packet between themselves.
		data = parsed
	default:
		return nil, errNotEncrypted
	}
	plain, err := data.Decrypt(packet.CipherFunction(cipher), session)
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(plain)
	if err != nil {
		return nil, err
	}
	if err := plain.Close(); err != nil {
		return nil, err
	}
	return out, nil
}

// sessionKey decrypts the key of the message with one of ours. The cipher it
// is for is 0 when only the data packet says.
func (r *recipient) sessionKey(part *packet.PrivateKey) (cipher uint8, key []byte, err error) {
	if part.Dummy() || part.Encrypted {
		return 0, nil, errMissingKey
	}
	err = r.key.Decrypt(part, nil)
	if err == nil {
		return uint8(r.key.CipherFunc), r.key.Key, nil
	}
	// Any other failure would only repeat itself, and takes as long.
	if !errors.As(err, new(pgperrors.UnsupportedError)) {
		return 0, nil, errMissingKey
	}
	return r.oldSessionKey(part)
}

// oldSessionKey is for the ciphers go-crypto does not know: it does not give
// their session keys, though it decrypted them.
func (r *recipient) oldSessionKey(part *packet.PrivateKey) (cipher uint8, key []byte, err error) {
	const header = 1 + 8 + 1 // version, key id, algorithm
	if r.key.Version != 3 || r.key.Algo != part.PubKeyAlgo || len(r.body) < header {
		return 0, nil, errMissingKey
	}
	first, rest := readMPI(r.body[header:])
	var plain []byte
	switch private := part.PrivateKey.(type) {
	case *rsa.PrivateKey:
		if len(first) > private.Size() {
			return 0, nil, errMissingKey
		}
		padded := make([]byte, private.Size())
		copy(padded[len(padded)-len(first):], first)
		//lint:ignore SA1019 OpenPGP has no other way to encrypt with RSA
		plain, err = rsa.DecryptPKCS1v15(nil, private, padded)
	case *elgamal.PrivateKey:
		second, _ := readMPI(rest)
		plain, err = elgamal.Decrypt(private, new(big.Int).SetBytes(first), new(big.Int).SetBytes(second))
	case *ecdh.PrivateKey:
		oid := curveOID(&part.PublicKey)
		if len(rest) == 0 || int(rest[0]) != len(rest)-1 || oid == nil {
			return 0, nil, errMissingKey
		}
		plain, err = ecdh.Decrypt(private, first, rest[1:], oid, part.Fingerprint)
	default:
		err = errMissingKey
	}
	if err != nil || len(plain) < 3 {
		return 0, nil, errMissingKey
	}
	key = plain[1 : len(plain)-2]
	if checksum(key) != binary.BigEndian.Uint16(plain[len(plain)-2:]) {
		return 0, nil, errMissingKey
	}
	return plain[0], key, nil
}

// curveOID is the id of the curve of a key, with its length.
func curveOID(key *packet.PublicKey) []byte {
	body, err := keyBody(key)
	at := 1 + 4 + 1 // version, creation time, algorithm
	if key.Version == 6 {
		at += 4 // length of the key material
	}
	if err != nil || len(body) <= at || len(body) <= at+int(body[at]) {
		return nil
	}
	return body[at : at+1+int(body[at])]
}

// readMPI takes a number in OpenPGP's form off b; nil when it is cut short.
func readMPI(b []byte) (number, rest []byte) {
	if len(b) < 2 {
		return nil, nil
	}
	size := (int(binary.BigEndian.Uint16(b)) + 7) / 8
	if b = b[2:]; len(b) < size {
		return nil, nil
	}
	return b[:size], b[size:]
}

// content is what a message carries.
type content struct {
	data []byte
	// signatures over data, the outermost first; nil for one that was
	// announced and is missing.
	signatures [][]byte
}

// readContent reads a message that is not encrypted (any more): a literal text
// with signatures around it, all of it perhaps compressed.
func readContent(message []byte, layer int) (content, error) {
	var out content
	var before, after [][]byte
	found, announced := false, 0
	for r := packet.NewOpaqueReader(bytes.NewReader(message)); ; {
		p, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return content{}, err
		}
		switch {
		case p.Tag == tagSignature && found:
			after = append(after, p.Contents)
		case p.Tag == tagMarker || p.Tag == tagPadding || p.Tag >= firstPrivateTag:
		case found:
			// A second text would be shown without being signed.
			return content{}, errTrailing
		case p.Tag == tagSignature:
			before = append(before, p.Contents)
		case p.Tag == tagOnePass:
			announced++
		case p.Tag == tagLiteral:
			found = true
			if out.data, err = literalText(p.Contents); err != nil {
				return content{}, err
			}
		case p.Tag == tagCompressed:
			found = true
			if layer == maxLayers {
				return content{}, errTooManyLayers
			}
			inside, err := decompress(p)
			if err != nil {
				return content{}, err
			}
			if out, err = readContent(inside, layer+1); err != nil {
				return content{}, err
			}
		default:
			return content{}, fmt.Errorf("unexpected packet type: %d", p.Tag)
		}
	}
	if !found {
		return content{}, errNoMessage
	}
	for len(after) < announced {
		after = append(after, nil)
	}
	// The announcements nest: the signature that comes last is the outermost.
	slices.Reverse(after)
	out.signatures = slices.Concat(before, after, out.signatures)
	return out, nil
}

// literalText is the text of a literal data packet, after its format, file
// name and date.
func literalText(body []byte) ([]byte, error) {
	if len(body) < 2 || len(body) < 2+int(body[1])+4 {
		return nil, errNoMessage
	}
	text := body[2+int(body[1])+4:]
	if len(text) > maxPlaintext {
		return nil, errTooLarge
	}
	return text, nil
}

func decompress(p *packet.OpaquePacket) ([]byte, error) {
	compressed, err := parsePacket[*packet.Compressed](p.Tag, p.Contents)
	if err != nil {
		return nil, err
	}
	out, err := io.ReadAll(io.LimitReader(compressed.Body, maxExpanded+1))
	if len(out) > maxExpanded {
		return nil, errTooLarge
	}
	return out, err
}
