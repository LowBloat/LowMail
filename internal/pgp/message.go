package pgp

import (
	"bytes"
	"errors"
	"regexp"
	"strings"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	pgperrors "github.com/ProtonMail/go-crypto/openpgp/errors"
	"golang.org/x/text/encoding/unicode"
)

const (
	beginMessage = "-----BEGIN PGP MESSAGE-----"
	endMessage   = "-----END PGP MESSAGE-----"
	beginSigned  = "-----BEGIN PGP SIGNED MESSAGE-----"
	endSignature = "-----END PGP SIGNATURE-----"
)

// maxSignatures looked at in one message: each may be over all of its text.
const maxSignatures = 8

// OwnKey is one of the account's own keys, for decrypting.
type OwnKey struct {
	Fingerprint string
	// KeyIDs of the key and its subkeys.
	KeyIDs []string
	// Unlocked is the key with its secret parts usable, nil when it is locked.
	Unlocked *SecretKey
}

// KnownKey is a public key for checking signatures, and where it came from.
type KnownKey struct {
	Key *PublicKey
	// Source is own, import, attachment, wkd or autocrypt.
	Source string
}

// Context is what the account knows, for reading.
type Context struct {
	Own []OwnKey
	// Lookup finds the public keys that have one of the key ids, on the key
	// itself or on a subkey. The keys tried first are to come first.
	Lookup func(ids []string) []KnownKey
}

// Opened is the result of opening a message.
type Opened struct {
	// Raw is the message to show when decrypting replaced its body: the outer
	// headers with the decrypted entity; nil when it is shown as it is.
	Raw []byte
	// Info is nil for a message without OpenPGP.
	Info *model.PGPInfo
	// InlineText of inline OpenPGP is the text to show instead of the
	// message's own.
	InlineText *string
}

// rootType is the content type of a message and its protocol parameter, both
// in lower case.
func rootType(m *mailparse.Message) (contentType, protocol string) {
	t := m.Root().ContentType()
	if t == nil {
		return "text/plain", ""
	}
	protocol, _ = t.Param("protocol")
	return t.Type + "/" + t.Subtype, netx.LowerASCII(strings.TrimSpace(protocol))
}

func isEncryptedRoot(m *mailparse.Message) bool {
	contentType, protocol := rootType(m)
	return contentType == "multipart/encrypted" && protocol == "application/pgp-encrypted"
}

func isSignedRoot(m *mailparse.Message) bool {
	contentType, protocol := rootType(m)
	return contentType == "multipart/signed" && protocol == "application/pgp-signature"
}

// IsEncrypted says whether the message is encrypted (PGP/MIME or an inline
// block), without any key: cheap enough for every message read.
func IsEncrypted(raw []byte) bool {
	m, ok := mailparse.Parse(raw)
	if !ok {
		return false
	}
	// Inline OpenPGP lives in the text of the message.
	text, _ := m.FirstText()
	return isEncryptedRoot(m) || strings.Contains(text, beginMessage)
}

// IsMIMEEncrypted says whether the message is PGP/MIME encrypted: its parts
// are inside.
func IsMIMEEncrypted(raw []byte) bool {
	m, ok := mailparse.Parse(raw)
	return ok && isEncryptedRoot(m)
}

// HasPGP says whether the message has anything OpenPGP.
func HasPGP(raw []byte) bool {
	m, ok := mailparse.Parse(raw)
	if !ok {
		return false
	}
	text, _ := m.FirstText()
	return isEncryptedRoot(m) || isSignedRoot(m) || strings.Contains(text, beginMessage) || strings.Contains(text, beginSigned)
}

// Open opens a message: it decrypts PGP/MIME and inline blocks with the
// unlocked keys of known, and checks signatures. from is the address of the
// sender, "" when it is not known.
func Open(raw []byte, known *Context, from string) Opened {
	m, ok := mailparse.Parse(raw)
	if !ok {
		return Opened{}
	}
	if isEncryptedRoot(m) {
		return openEncrypted(raw, m, known, from)
	}
	if isSignedRoot(m) {
		return Opened{Info: &model.PGPInfo{Signature: verifySigned(m, known, from)}}
	}
	text, _ := m.FirstText()
	if before, block, after, ok := cutBlock(text, beginMessage, endMessage); ok {
		result := decrypt([]byte(block), known, from)
		info := result.info()
		info.Inline = true
		opened := Opened{Info: info}
		if result.state == model.Decrypted {
			opened.InlineText = joined(before, result.plaintext, after)
		}
		return opened
	}
	if before, block, after, ok := cutBlock(text, beginSigned, endSignature); ok {
		info := &model.PGPInfo{Inline: true, Signature: badSignature()}
		signed, _ := clearsign.Decode([]byte(block))
		if signed == nil {
			return Opened{Info: info}
		}
		bodies := signatures([]byte(block[strings.LastIndex(block, "-----BEGIN PGP SIGNATURE-----"):]))
		if bodies == nil {
			return Opened{Info: info}
		}
		info.Signature = known.judge(bodies, signed.Bytes, from)
		return Opened{Info: info, InlineText: joined(before, signed.Plaintext, after)}
	}
	return Opened{}
}

// cutBlock finds the armored block in a text.
func cutBlock(text, begin, end string) (before, block, after string, ok bool) {
	a := strings.Index(text, begin)
	if a < 0 {
		return "", "", "", false
	}
	b := strings.Index(text[a:], end)
	if b < 0 {
		return "", "", "", false
	}
	b += a + len(end)
	return text[:a], text[a:b], text[b:], true
}

func joined(before string, clear []byte, after string) *string {
	// Each letter that is not UTF-8 (old programs did not say what they used)
	// leaves a mark of its own.
	clear, _ = unicode.UTF8.NewDecoder().Bytes(clear)
	text := before + strings.ReplaceAll(string(clear), "\r\n", "\n") + after
	return &text
}

func (d *decryption) info() *model.PGPInfo {
	info := &model.PGPInfo{Encrypted: true, Decryption: &d.state, Keys: d.locked, Signature: d.signature}
	if d.failure != nil {
		reason := d.failure.Error()
		info.Error = &reason
	}
	return info
}

func openEncrypted(raw []byte, m *mailparse.Message, known *Context, from string) Opened {
	result := failed(errPartMissing)
	for i, part := range m.Root().Children() {
		if i > 0 && part.Kind() != mailparse.KindMultipart && !part.ContentType().Is("application", "pgp-encrypted") {
			result = decrypt(part.Decoded(), known, from)
			break
		}
	}
	info := result.info()
	if result.state != model.Decrypted {
		return Opened{Info: info}
	}
	shown := synthesize(raw, result.plaintext)
	if info.Signature == nil {
		// A signed entity inside (RFC 3156 section 6.1).
		if inner, ok := mailparse.Parse(shown); ok && isSignedRoot(inner) {
			info.Signature = verifySigned(inner, known, from)
		}
	}
	return Opened{Raw: shown, Info: info}
}

// verifySigned checks the signature of a multipart/signed message.
func verifySigned(m *mailparse.Message, known *Context, from string) *model.SignatureStatus {
	parts := m.Root().Children()
	for i, part := range parts {
		if i > 0 && part.ContentType().Is("application", "pgp-signature") {
			if bodies := signatures(part.Decoded()); bodies != nil {
				return known.judge(bodies, toCRLF(signedBytes(parts[0])), from)
			}
			break
		}
	}
	return badSignature()
}

// signedBytes are what the signature over a part covers. When its body is empty
// the blank line after the header fields may be the line break of the boundary,
// which is not part of it (RFC 2046 section 5.1.1).
func signedBytes(part *mailparse.Part) []byte {
	raw := part.Raw()
	_, body, end := part.Offsets()
	if after := part.Message().Raw()[max(body, end):]; body < end || !bytes.HasPrefix(after, []byte("--")) {
		return raw
	}
	return bytes.TrimSuffix(bytes.TrimSuffix(raw, []byte("\n")), []byte("\r"))
}

// signatures are the packets of a detached signature, armored or binary; nil
// when it has none.
func signatures(data []byte) [][]byte {
	if kind, block, _, err := dearmor(data); err == nil {
		if kind != typeSignature {
			return nil
		}
		data = block
	}
	packets, err := splitSignatures(data)
	if err != nil {
		return nil
	}
	return packets
}

func badSignature() *model.SignatureStatus {
	return &model.SignatureStatus{State: model.SignatureBad}
}

// judge checks the signatures over data and gives the one that says most about
// the sender: the first by a key of theirs, else the first of all. It is nil
// without signatures.
func (c *Context) judge(bodies [][]byte, data []byte, from string) *model.SignatureStatus {
	var first *model.SignatureStatus
	for i, body := range bodies {
		if i == maxSignatures {
			break
		}
		status := c.judgeOne(body, data, from)
		if status.State == model.SignatureVerified {
			return status
		}
		if first == nil {
			first = status
		}
	}
	return first
}

func (c *Context) judgeOne(body, data []byte, from string) *model.SignatureStatus {
	s, err := readSignature(body)
	if err != nil {
		if weakHash(body) || !errors.As(err, new(pgperrors.UnsupportedError)) {
			return badSignature()
		}
		// Made by a kind of key that cannot be known here.
		return &model.SignatureStatus{State: model.SignatureUnknownKey}
	}
	created := s.CreationTime.UnixMilli()
	status := &model.SignatureStatus{State: model.SignatureUnknownKey, Created: &created}
	id := s.issuerID()
	if id == "" {
		return status
	}
	status.KeyID = &id
	if c.Lookup == nil {
		return status
	}
	name := func(k KnownKey, state model.SignatureState) *model.SignatureStatus {
		signer, fingerprint := k.Key.UserID(), k.Key.Fingerprint()
		status.State, status.Signer, status.Fingerprint, status.Source = state, &signer, &fingerprint, &k.Source
		return status
	}
	keys := c.Lookup([]string{id})
	for _, k := range keys {
		for _, key := range k.Key.signingKeys(id) {
			if s.verifyData(data, key) != nil {
				continue
			}
			if k.Key.Names(from) {
				return name(k, model.SignatureVerified)
			}
			return name(k, model.SignatureMismatch)
		}
	}
	if len(keys) > 0 {
		return name(keys[0], model.SignatureBad)
	}
	return status
}

// synthesize gives the message to show for a decrypted MIME entity: the outer
// header fields without Content-*, then the entity. Of the entity's own fields
// it keeps Content-* and the subject, which replaces the outer one ("protected
// headers"). The others must not count: a From inside would be shown as the
// sender, while the signature was checked for the one outside.
func synthesize(outer, inner []byte) []byte {
	head, _ := splitHead(outer)
	innerHead, body := splitHead(inner)
	fields := headerFields(innerHead)
	if len(fields) > 0 && !fieldPattern.Match(fields[0]) {
		// Text without header fields, as from somebody who encrypted by hand.
		fields, body = nil, inner
	}
	var kept []byte
	subject := false
	for _, field := range fields {
		name := fieldName(field)
		if name == "subject" {
			subject = true
		} else if !strings.HasPrefix(name, "content-") {
			continue
		}
		kept = append(kept, field...)
	}
	out := make([]byte, 0, len(head)+len(kept)+len(body)+4)
	for _, field := range headerFields(head) {
		name := fieldName(field)
		if strings.HasPrefix(name, "content-") || subject && name == "subject" {
			continue
		}
		out = append(out, field...)
	}
	out = append(out, kept...)
	if len(out) > 0 && out[len(out)-1] != '\n' {
		out = append(out, "\r\n"...)
	}
	out = append(out, "\r\n"...)
	return append(out, body...)
}

var fieldPattern = regexp.MustCompile(`^[!-9;-~]+[ \t]*:`)

// splitHead gives the header block, with its last line break, and the body.
func splitHead(raw []byte) (head, body []byte) {
	if rest, ok := bytes.CutPrefix(raw, []byte("\r\n")); ok {
		return nil, rest
	}
	if rest, ok := bytes.CutPrefix(raw, []byte("\n")); ok {
		return nil, rest
	}
	crlf, lf := bytes.Index(raw, []byte("\r\n\r\n")), bytes.Index(raw, []byte("\n\n"))
	switch {
	case crlf >= 0 && (lf < 0 || crlf < lf):
		return raw[:crlf+2], raw[crlf+4:]
	case lf >= 0:
		return raw[:lf+1], raw[lf+2:]
	}
	return raw, nil
}

// headerFields are the fields of a header block, each with its folded lines
// and line breaks.
func headerFields(head []byte) [][]byte {
	var fields [][]byte
	start := 0
	for pos := 0; pos < len(head); {
		end := len(head)
		if i := bytes.IndexByte(head[pos:], '\n'); i >= 0 {
			end = pos + i + 1
		}
		if end == len(head) || head[end] != ' ' && head[end] != '\t' {
			fields = append(fields, head[start:end])
			start = end
		}
		pos = end
	}
	return fields
}

func fieldName(field []byte) string {
	name, _, _ := bytes.Cut(field, []byte(":"))
	return netx.LowerASCII(strings.TrimSpace(string(name)))
}

// toCRLF turns a lone LF into CRLF: the canonical form signatures are made
// over.
func toCRLF(data []byte) []byte {
	out := make([]byte, 0, len(data)+len(data)/32)
	previous := byte(0)
	for _, b := range data {
		if b == '\n' && previous != '\r' {
			out = append(out, '\r')
		}
		out = append(out, b)
		previous = b
	}
	return out
}
