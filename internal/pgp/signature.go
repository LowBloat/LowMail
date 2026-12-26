package pgp

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"slices"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	//lint:ignore SA1019 crypto.RIPEMD160, of old signatures
	_ "golang.org/x/crypto/ripemd160"
)

// Packet tags (RFC 9580 section 5).
const (
	tagSessionKey     = 1
	tagSignature      = 2
	tagOnePass        = 4
	tagSecretKey      = 5
	tagPublicKey      = 6
	tagSecretSubkey   = 7
	tagCompressed     = 8
	tagEncrypted      = 9
	tagMarker         = 10
	tagLiteral        = 11
	tagUserID         = 13
	tagPublicSubkey   = 14
	tagAttribute      = 17
	tagEncryptedMDC   = 18
	tagEncryptedGnuPG = 20
	tagPadding        = 21
	// firstPrivateTag begins the tags that may be skipped when unknown.
	firstPrivateTag = 40
)

// Hash algorithm ids.
const (
	hashSHA1      = 2
	hashRIPEMD160 = 3
)

// signature is a signature packet.
type signature struct {
	*packet.Signature
	// body is the packet as read, to write it again unchanged.
	body []byte
	// v3 marks the old format, which signs user ids in its own way.
	v3 bool
}

// readSignature reads the body of a signature packet. go-crypto knows neither
// version 3 signatures nor RIPEMD-160, both in old mail and old keys: such a
// signature is read in a form it does know and then put right.
func readSignature(body []byte) (*signature, error) {
	switch {
	case len(body) > 19 && (body[0] == 2 || body[0] == 3) && body[1] == 5:
		kind, created, issuer, algorithm, hash := body[2], body[3:7], body[7:15], body[15], body[16]
		v4 := []byte{4, kind, algorithm, hash, 0, 6, 5, 2}
		v4 = append(v4, created...)
		v4 = append(v4, 0, 10, 9, 16)
		v4 = append(v4, issuer...)
		v4 = append(v4, body[17:]...)
		sig, err := parseV4(v4)
		if err != nil {
			return nil, err
		}
		sig.HashSuffix = body[2:7]
		return &signature{Signature: sig, body: body, v3: true}, nil
	case len(body) > 4 && body[0] == 4:
		sig, err := parseV4(body)
		if err != nil {
			return nil, err
		}
		return &signature{Signature: sig, body: body}, nil
	}
	sig, err := parsePacket[*packet.Signature](tagSignature, body)
	if err != nil {
		return nil, err
	}
	return &signature{Signature: sig, body: body}, nil
}

func parseV4(body []byte) (*packet.Signature, error) {
	if body[3] != hashRIPEMD160 {
		return parsePacket[*packet.Signature](tagSignature, body)
	}
	body = slices.Clone(body)
	body[3] = hashSHA1
	sig, err := parsePacket[*packet.Signature](tagSignature, body)
	if err != nil {
		return nil, err
	}
	sig.Hash = crypto.RIPEMD160
	sig.HashSuffix[3] = hashRIPEMD160
	return sig, nil
}

// parsePacket reads the body of a packet.
func parsePacket[P packet.Packet](tag uint8, body []byte) (P, error) {
	p, err := (&packet.OpaquePacket{Tag: tag, Contents: body}).Parse()
	if err != nil {
		var none P
		return none, err
	}
	return p.(P), nil
}

func writePacket(out *bytes.Buffer, tag uint8, body []byte) error {
	return (&packet.OpaquePacket{Tag: tag, Contents: body}).Serialize(out)
}

// issuerID is the key id of the signer as the signature gives it, "" when it
// does not. Nothing proves it.
func (s *signature) issuerID() string {
	if s.IssuerKeyId == nil {
		return ""
	}
	return keyIDHex(*s.IssuerKeyId)
}

func keyIDHex(id uint64) string { return fmt.Sprintf("%016X", id) }

// verifyUserID checks a certification or its revocation by key itself.
func (s *signature) verifyUserID(id []byte, key *packet.PublicKey) error {
	h, err := s.PrepareVerify()
	if err != nil {
		return err
	}
	if err := key.SerializeForHash(h); err != nil {
		return err
	}
	if !s.v3 {
		h.Write(binary.BigEndian.AppendUint32([]byte{0xb4}, uint32(len(id))))
	}
	h.Write(id)
	return s.verify(h, key)
}

// ripemdPrefix begins what RSA signs for RIPEMD-160 in OpenPGP (RFC 9580
// section 5.2.3.1). Go has the other object id of this hash there.
var ripemdPrefix = []byte("\x30\x21\x30\x09\x06\x05\x2B\x24\x03\x02\x01\x05\x00\x04\x14")

// verify checks the signature over what was written to h.
func (s *signature) verify(h hash.Hash, key *packet.PublicKey) error {
	public, isRSA := key.PublicKey.(*rsa.PublicKey)
	if !isRSA || s.Hash != crypto.RIPEMD160 || s.RSASignature == nil {
		return key.VerifySignature(h, s.Signature)
	}
	h.Write(s.HashSuffix)
	number := s.RSASignature.Bytes()
	if len(number) > public.Size() {
		return rsa.ErrVerification
	}
	padded := append(make([]byte, public.Size()-len(number)), number...)
	return rsa.VerifyPKCS1v15(public, 0, h.Sum(bytes.Clone(ripemdPrefix)), padded)
}

// verifyKeys checks a signature by key over one or two keys: a statement about
// a key, a binding or their revocation.
func (s *signature) verifyKeys(key *packet.PublicKey, over ...*packet.PublicKey) error {
	h, err := s.PrepareVerify()
	if err != nil {
		return err
	}
	for _, k := range over {
		if err := k.SerializeForHash(h); err != nil {
			return err
		}
	}
	return s.verify(h, key)
}

var errNotBound = errors.New("the subkey did not sign that it belongs to the key")

// verifyBinding checks the binding of a subkey to its primary key.
func (s *signature) verifyBinding(primary, sub *packet.PublicKey) error {
	if err := s.verifyKeys(primary, primary, sub); err != nil || !s.FlagSign {
		return err
	}
	// Without the subkey's own word anybody could claim somebody else's
	// signing subkey, and what it signed.
	if s.EmbeddedSignature == nil || s.EmbeddedSignature.SigType != packet.SigTypePrimaryKeyBinding {
		return errNotBound
	}
	back := signature{Signature: s.EmbeddedSignature}
	return back.verifyKeys(sub, primary, sub)
}

var errNotOverData = errors.New("the signature is not one over a text")

// verifyData checks a signature over data.
func (s *signature) verifyData(data []byte, key *packet.PublicKey) error {
	h, err := s.PrepareVerify()
	if err != nil {
		return err
	}
	switch s.SigType {
	case packet.SigTypeBinary:
		h.Write(data)
	case packet.SigTypeText:
		openpgp.NewCanonicalTextHash(h).Write(data)
	default:
		return errNotOverData
	}
	return s.verify(h, key)
}

// splitSignatures are the bodies of the signature packets that data begins
// with.
func splitSignatures(data []byte) ([][]byte, error) {
	var out [][]byte
	for r := packet.NewOpaqueReader(bytes.NewReader(data)); ; {
		p, err := r.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		if p.Tag == tagSignature {
			out = append(out, p.Contents)
		}
	}
}

// weakHash says that a signature is made with MD5: anybody can find two texts
// for one such signature.
func weakHash(body []byte) bool {
	const md5 = 1
	return len(body) > 16 && (body[0] == 4 && body[3] == md5 || body[0] < 4 && body[16] == md5)
}
