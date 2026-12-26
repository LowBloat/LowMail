package pgp

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/google/uuid"
)

// Protection is what to do to an outgoing message.
type Protection struct {
	// Sign with this unlocked key; nil leaves the message unsigned.
	Sign *SecretKey
	// EncryptTo are the keys to encrypt to, the sender's own included; without
	// any the message is not encrypted.
	EncryptTo []*PublicKey
	// Hidden keys are encrypted to as well, without naming them (Bcc
	// recipients).
	Hidden []*PublicKey
	// Autocrypt is a complete header field to add, with its line break.
	Autocrypt string
}

// Protect signs, encrypts or does both to a message as PGP/MIME: its Content-*
// header fields and its body become the protected entity, the other header
// fields stay outside.
func Protect(raw []byte, p Protection) ([]byte, error) {
	if p.Sign == nil && len(p.EncryptTo) == 0 {
		if len(p.Hidden) > 0 {
			return nil, apperr.NewInternal("The message could not be encrypted.").WithDetail("only hidden recipients")
		}
		return append([]byte(p.Autocrypt), raw...), nil
	}
	head, body := splitHead(raw)
	out := bytes.NewBufferString(p.Autocrypt)
	var entity []byte
	for _, field := range headerFields(head) {
		if strings.HasPrefix(fieldName(field), "content-") {
			entity = append(entity, field...)
		} else {
			out.Write(field)
		}
	}
	entity = append(entity, "\r\n"...)
	entity = toCRLF(append(entity, body...))
	boundary := "lm-pgp-" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if len(p.EncryptTo) == 0 {
		if err := writeSigned(out, entity, p.Sign, boundary); err != nil {
			return nil, err
		}
	} else if err := writeEncrypted(out, entity, p, boundary); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// writeSigned writes a multipart/signed body with its Content-Type field.
func writeSigned(out *bytes.Buffer, entity []byte, key *SecretKey, boundary string) error {
	const message = "The message could not be signed."
	signer, err := key.signer()
	if err != nil {
		return err
	}
	s, err := sign(entity, signer)
	if err != nil {
		return internal(message, err)
	}
	var data bytes.Buffer
	if err := s.Serialize(&data); err != nil {
		return internal(message, err)
	}
	armored, err := enarmor(typeSignature, data.Bytes())
	if err != nil {
		return internal(message, err)
	}
	hash := strings.ToLower(strings.ReplaceAll(s.Hash.String(), "-", ""))
	fmt.Fprintf(out, "Content-Type: multipart/signed; micalg=pgp-%s;\r\n"+
		" protocol=\"application/pgp-signature\"; boundary=\"%s\"\r\n\r\n", hash, boundary)
	out.WriteString("This is an OpenPGP/MIME signed message (RFC 4880 and 3156)\r\n")
	fmt.Fprintf(out, "--%s\r\n", boundary)
	out.Write(entity)
	fmt.Fprintf(out, "\r\n--%s\r\n", boundary)
	out.WriteString("Content-Type: application/pgp-signature; name=\"signature.asc\"\r\n" +
		"Content-Description: OpenPGP digital signature\r\n" +
		"Content-Disposition: attachment; filename=\"signature.asc\"\r\n\r\n")
	out.Write(toCRLF([]byte(armored)))
	fmt.Fprintf(out, "--%s--\r\n", boundary)
	return nil
}

// writeEncrypted writes a multipart/encrypted body with its Content-Type
// field.
func writeEncrypted(out *bytes.Buffer, entity []byte, p Protection, boundary string) error {
	data, err := encrypt(entity, p)
	if err != nil {
		return err
	}
	armored, err := enarmor(typeMessage, data)
	if err != nil {
		return internal("The message could not be encrypted.", err)
	}
	fmt.Fprintf(out, "Content-Type: multipart/encrypted;\r\n"+
		" protocol=\"application/pgp-encrypted\"; boundary=\"%s\"\r\n\r\n", boundary)
	out.WriteString("This is an OpenPGP/MIME encrypted message (RFC 4880 and 3156)\r\n")
	fmt.Fprintf(out, "--%s\r\n", boundary)
	out.WriteString("Content-Type: application/pgp-encrypted\r\n" +
		"Content-Description: PGP/MIME version identification\r\n\r\nVersion: 1\r\n\r\n")
	fmt.Fprintf(out, "--%s\r\n", boundary)
	out.WriteString("Content-Type: application/octet-stream; name=\"encrypted.asc\"\r\n" +
		"Content-Description: OpenPGP encrypted message\r\n" +
		"Content-Disposition: inline; filename=\"encrypted.asc\"\r\n\r\n")
	out.Write(toCRLF([]byte(armored)))
	fmt.Fprintf(out, "--%s--\r\n", boundary)
	return nil
}

// encrypt makes the OpenPGP message: the session key for every recipient, then
// the text, signed when there is a key for it. It is the oldest format with
// integrity protection, which every program reads.
func encrypt(text []byte, p Protection) ([]byte, error) {
	const message = "The message could not be encrypted."
	var out bytes.Buffer
	session := make([]byte, packet.CipherAES256.KeySize())
	rand.Read(session)
	to := func(keys []*PublicKey, hidden bool) error {
		for _, key := range keys {
			targets := key.encryptionKeys()
			if len(targets) == 0 {
				return apperr.NewInvalid("The key " + key.Fingerprint() + " cannot encrypt.")
			}
			for _, target := range targets {
				err := packet.SerializeEncryptedKeyAEADwithHiddenOption(&out, target, packet.CipherAES256, false, session, hidden, config())
				if err != nil {
					return internal(message, err)
				}
			}
		}
		return nil
	}
	if err := to(p.EncryptTo, false); err != nil {
		return nil, err
	}
	if err := to(p.Hidden, true); err != nil {
		return nil, err
	}

	var s *packet.Signature
	var inside bytes.Buffer
	if p.Sign != nil {
		signer, err := p.Sign.signer()
		if err != nil {
			return nil, err
		}
		if s, err = sign(text, signer); err != nil {
			return nil, internal(message, err)
		}
		announcement := packet.OnePassSignature{
			Version: 3, SigType: s.SigType, Hash: s.Hash, PubKeyAlgo: s.PubKeyAlgo, KeyId: signer.KeyId, IsLast: true,
		}
		if s.Version == 6 {
			announcement.Version, announcement.KeyFingerprint, announcement.Salt = 6, signer.Fingerprint, s.Salt()
		}
		if err := announcement.Serialize(&inside); err != nil {
			return nil, internal(message, err)
		}
	}
	// Binary text without a file name or date.
	if err := writePacket(&inside, tagLiteral, append([]byte{'b', 0, 0, 0, 0, 0}, text...)); err != nil {
		return nil, internal(message, err)
	}
	if s != nil {
		if err := s.Serialize(&inside); err != nil {
			return nil, internal(message, err)
		}
	}
	w, err := packet.SerializeSymmetricallyEncrypted(&out, packet.CipherAES256, false, packet.CipherSuite{}, session, config())
	if err != nil {
		return nil, internal(message, err)
	}
	if _, err := w.Write(inside.Bytes()); err != nil {
		return nil, internal(message, err)
	}
	if err := w.Close(); err != nil {
		return nil, internal(message, err)
	}
	return out.Bytes(), nil
}

var errLocked = errors.New("the key is locked")

// sign makes a signature over data.
func sign(data []byte, key *packet.PrivateKey) (*packet.Signature, error) {
	if key.Encrypted {
		return nil, errLocked
	}
	s := &packet.Signature{
		Version: key.Version, SigType: packet.SigTypeBinary, PubKeyAlgo: key.PubKeyAlgo, Hash: hashFor(&key.PublicKey),
		CreationTime:      time.Now(),
		IssuerKeyId:       &key.KeyId,
		IssuerKeyVersion:  uint8(key.Version),
		IssuerFingerprint: key.Fingerprint,
	}
	h, err := s.PrepareSign(config())
	if err != nil {
		return nil, err
	}
	h.Write(data)
	if err := s.Sign(h, key, config()); err != nil {
		return nil, err
	}
	return s, nil
}

// hashFor is the hash to sign with: SHA-256, or a longer one for a key that is
// stronger than it. Other programs refuse the short one there.
func hashFor(key *packet.PublicKey) crypto.Hash {
	switch key.PubKeyAlgo {
	case packet.PubKeyAlgoEd448, packet.PubKeyAlgoMldsa65Ed25519, packet.PubKeyAlgoMldsa87Ed448:
		return crypto.SHA512
	case packet.PubKeyAlgoSlhdsaShake256s:
		return crypto.SHA3_512
	case packet.PubKeyAlgoSlhdsaShake128s, packet.PubKeyAlgoSlhdsaShake128f:
		return crypto.SHA3_256
	}
	if curve, err := key.Curve(); err == nil {
		switch curve {
		case packet.CurveNistP384, packet.CurveBrainpoolP384:
			return crypto.SHA384
		case packet.CurveNistP521, packet.CurveBrainpoolP512, packet.Curve448:
			return crypto.SHA512
		}
	}
	return crypto.SHA256
}
