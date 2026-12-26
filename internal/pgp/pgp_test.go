package pgp

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

const (
	passphrase = "correct horse battery"
	secretWord = "zanzibarquokka"
)

type party struct {
	email            string
	locked, unlocked *SecretKey
}

func (p *party) public() *PublicKey { return p.locked.Public() }

func newParty(name, email string) func() *party {
	return sync.OnceValue(func() *party {
		locked, err := Generate(name, email, passphrase)
		if err != nil {
			panic(err)
		}
		unlocked, err := locked.Unlock(passphrase)
		if err != nil {
			panic(err)
		}
		return &party{email, locked, unlocked}
	})
}

var (
	alice   = newParty("Alice", "alice@lowmail.test")
	bob     = newParty("Bob", "bob@lowmail.test")
	mallory = newParty("Mallory", "mallory@example.com")
)

// reading is what somebody who has the key me knows: the public keys known.
func reading(me *party, unlocked bool, known ...*party) *Context {
	c := &Context{Lookup: func(ids []string) (found []KnownKey) {
		for _, p := range known {
			if slices.ContainsFunc(p.public().KeyIDs(), func(id string) bool { return slices.Contains(ids, id) }) {
				found = append(found, KnownKey{p.public(), "import"})
			}
		}
		return found
	}}
	own := OwnKey{Fingerprint: me.public().Fingerprint(), KeyIDs: me.public().KeyIDs()}
	if unlocked {
		own.Unlocked = me.unlocked
	}
	c.Own = []OwnKey{own}
	return c
}

func plainMessage(from, to string) []byte {
	return []byte("From: " + from + "\r\nTo: " + to + "\r\nSubject: Plans\r\nDate: Mon, 7 Dec 2026 10:00:00 +0000\r\n" +
		"Message-ID: <plans@lowmail.test>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n" +
		"Content-Transfer-Encoding: 8bit\r\n\r\nThe " + secretWord + " meets at noon.\r\n-- \r\nAlice\r\n")
}

func protect(t *testing.T, raw []byte, p Protection) []byte {
	t.Helper()
	out, err := Protect(raw, p)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func parts(t *testing.T, raw []byte) []*mailparse.Part {
	t.Helper()
	m, ok := mailparse.Parse(raw)
	if !ok {
		t.Fatal("not a message")
	}
	return m.Root().Children()
}

func signatureState(t *testing.T, o Opened) model.SignatureState {
	t.Helper()
	if o.Info == nil || o.Info.Signature == nil {
		t.Fatal("no signature found")
	}
	return o.Info.Signature.State
}

func decryptionState(t *testing.T, o Opened) model.Decryption {
	t.Helper()
	if o.Info == nil || o.Info.Decryption == nil {
		t.Fatal("not found to be encrypted")
	}
	return *o.Info.Decryption
}

func wantKind(t *testing.T, err error, kind apperr.Kind) {
	t.Helper()
	if got := apperr.KindOf(err); err == nil || got != kind {
		t.Errorf("error %v is of kind %v, want %v", err, got, kind)
	}
}

func TestKeysAreGeneratedLockedAndNeedTheirPassphrase(t *testing.T) {
	t.Parallel()
	a := alice()
	if !a.locked.FullyLocked() || a.unlocked.FullyLocked() {
		t.Error("secret parts are to be stored encrypted")
	}
	if !a.public().CanEncrypt() || len(a.public().encryptionKeys()) != 1 {
		t.Error("the key is to have one subkey for encryption")
	}
	if s, err := a.unlocked.signer(); err != nil || s != a.unlocked.primary.PrivateKey {
		t.Error("the primary key is to sign", err)
	}
	if got := a.public().Emails(); !slices.Equal(got, []string{"alice@lowmail.test"}) {
		t.Error(got)
	}
	_, err := a.locked.Unlock("not the passphrase")
	wantKind(t, err, apperr.Auth)
	_, err = Generate("Short", "short@lowmail.test", "short")
	wantKind(t, err, apperr.Invalid)
	_, err = Generate("Nobody", "nobody", passphrase)
	wantKind(t, err, apperr.Invalid)

	// The armored export stays locked and reads back to the same key.
	armored, err := a.locked.Armor()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ReadSecretKey(armored)
	if err != nil {
		t.Fatal(err)
	}
	if !back.FullyLocked() || back.Public().Fingerprint() != a.public().Fingerprint() {
		t.Error("the key changed on its way")
	}
	if again, err := back.Armor(); err != nil || again != armored {
		t.Error("reading and writing a key changes it", err)
	}
	if _, err := back.Unlock(passphrase); err != nil {
		t.Error(err)
	}

	// An unprotected key gets a passphrase before it is kept, and does not
	// leave the package without one.
	if text, err := a.unlocked.Armor(); err == nil || text != "" {
		t.Error("an unlocked key was written")
	}
	relocked, err := a.unlocked.Lock("another passphrase")
	if err != nil {
		t.Fatal(err)
	}
	if !relocked.FullyLocked() || a.unlocked.FullyLocked() {
		t.Error("Lock is to give a locked copy")
	}
	_, err = relocked.Unlock(passphrase)
	wantKind(t, err, apperr.Auth)
	if _, err := relocked.Unlock("another passphrase"); err != nil {
		t.Error(err)
	}

	// A private block is read as its public part.
	public, err := a.public().Armor()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(public, "PRIVATE") {
		t.Error("the public key has the private one")
	}
	for _, text := range []string{public, armored} {
		keys, err := ReadPublicKeys([]byte(text))
		if err != nil || len(keys) != 1 || keys[0].Fingerprint() != a.public().Fingerprint() {
			t.Fatal(keys, err)
		}
		if again, _ := keys[0].Armor(); again != public {
			t.Error("the public key changed on its way")
		}
	}
	_, err = ReadPublicKey([]byte("not a key"))
	wantKind(t, err, apperr.Invalid)
}

func TestNewKeysHaveTheirPreferences(t *testing.T) {
	t.Parallel()
	key, err := Generate(" Ann <\x00the> \tfirst ", "ann@lowmail.test", passphrase)
	if err != nil {
		t.Fatal(err)
	}
	facts := key.Public().Facts()
	if facts.UserID != "Ann the first <ann@lowmail.test>" {
		t.Errorf("%q", facts.UserID)
	}
	if facts.Algorithm != "Ed25519" || facts.Expires != nil || !facts.CanEncrypt {
		t.Error(facts)
	}
	s := key.Public().statement()
	if !s.FlagCertify || !s.FlagSign || s.FlagEncryptCommunications || !s.SEIPDv1 || s.SEIPDv2 {
		t.Error("wrong flags")
	}
	if !bytes.Equal(s.PreferredSymmetric, []byte{9, 7}) || !bytes.Equal(s.PreferredHash, []byte{8, 10}) || !bytes.Equal(s.PreferredCompression, []byte{0}) {
		t.Error("wrong preferences")
	}
	if len(s.Notations) != 0 {
		t.Error("the signature carries a notation")
	}
	b := key.Public().subkeys[0].signatures[0]
	if !b.FlagEncryptCommunications || !b.FlagEncryptStorage || b.FlagSign {
		t.Error("wrong flags on the subkey")
	}

	// Each secret part is protected in the way every program reads: with a
	// SHA-1 check, by AES-256 with a key from 16 MiB of salted SHA-256.
	for _, part := range key.parts() {
		var out bytes.Buffer
		if err := part.Serialize(&out); err != nil {
			t.Fatal(err)
		}
		public, err := keyBody(&part.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		p := split(t, out.Bytes())[0].body[len(public):]
		if !bytes.Equal(p[:4], []byte{254, 9, 3, 8}) || p[12] != 224 {
			t.Errorf("%x", p[:13])
		}
	}
	if bare, err := Generate("", "ann@lowmail.test", passphrase); err != nil || bare.Public().UserID() != "<ann@lowmail.test>" {
		t.Error(bare, err)
	}
	b2, err := json.Marshal(facts)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"fingerprint":"%s","userId":"Ann the first <ann@lowmail.test>","emails":["ann@lowmail.test"],"created":%d,"expires":null,"algorithm":"Ed25519","canEncrypt":true}`,
		facts.Fingerprint, facts.Created)
	if string(b2) != want {
		t.Error(string(b2))
	}
}

func TestSignedMessagesFollowRFC3156AndVerify(t *testing.T) {
	raw := plainMessage(alice().email, bob().email)
	signed := protect(t, raw, Protection{Sign: alice().unlocked})

	// Outer headers stay outside, the content headers move into the signed part.
	headBytes, _ := splitHead(signed)
	head := string(headBytes)
	if !strings.Contains(head, "Subject: Plans\r\n") ||
		!strings.Contains(head, "Content-Type: multipart/signed; micalg=pgp-sha256;\r\n protocol=\"application/pgp-signature\"") {
		t.Error(head)
	}
	if strings.Contains(head, "text/plain") || strings.Contains(head, "Content-Transfer-Encoding") {
		t.Error("the content headers stayed outside")
	}
	p := parts(t, signed)
	if len(p) != 2 || !p[0].ContentType().Is("text", "plain") || !p[1].ContentType().Is("application", "pgp-signature") {
		t.Fatal("wrong parts")
	}
	if !bytes.HasPrefix(p[1].Decoded(), []byte("-----BEGIN PGP SIGNATURE-----")) {
		t.Error("no armored signature")
	}
	if !bytes.Contains(signed, []byte("\r\n-----END PGP SIGNATURE-----\r\n--lm-pgp-")) {
		t.Error("wrong line breaks")
	}
	if !bytes.Contains(signed, []byte(secretWord)) {
		t.Error("signing is not to hide the text")
	}
	if !HasPGP(signed) || IsEncrypted(signed) || HasPGP(raw) {
		t.Error("not told apart")
	}

	// Verified by a reader who knows the key; on any line breaks.
	reader := reading(bob(), true, alice())
	opened := Open(signed, reader, alice().email)
	if signatureState(t, opened) != model.SignatureVerified {
		t.Fatal(opened.Info.Signature)
	}
	s := opened.Info.Signature
	if *s.Fingerprint != alice().public().Fingerprint() || *s.Signer != "Alice <alice@lowmail.test>" || *s.Source != "import" || *s.Created == 0 {
		t.Error(s)
	}
	if opened.Info.Encrypted || opened.Info.Decryption != nil || opened.Raw != nil {
		t.Error("a signed message is to be shown as it is")
	}
	lf := bytes.ReplaceAll(signed, []byte("\r\n"), []byte("\n"))
	if got := signatureState(t, Open(lf, reader, alice().email)); got != model.SignatureVerified {
		t.Error("with LF line breaks:", got)
	}

	// Another sender's address: good signature, but not theirs.
	if got := signatureState(t, Open(signed, reader, mallory().email)); got != model.SignatureMismatch {
		t.Error(got)
	}

	// An unknown signer.
	unknown := Open(signed, reading(bob(), true, mallory()), alice().email)
	if signatureState(t, unknown) != model.SignatureUnknownKey || unknown.Info.Signature.KeyID == nil || unknown.Info.Signature.Fingerprint != nil {
		t.Error(unknown.Info.Signature)
	}

	// Tampered text.
	tampered := bytes.ReplaceAll(signed, []byte("meets at noon"), []byte("meets at nine"))
	if got := signatureState(t, Open(tampered, reader, alice().email)); got != model.SignatureBad {
		t.Error(got)
	}

	// Signed by Mallory's key while claiming Alice's address: never verified.
	forged := protect(t, raw, Protection{Sign: mallory().unlocked})
	if got := signatureState(t, Open(forged, reading(bob(), true, alice(), mallory()), alice().email)); got != model.SignatureMismatch {
		t.Error(got)
	}

	// Nor by one that lacks its signature.
	cut := bytes.Replace(signed, []byte("-----BEGIN PGP SIGNATURE-----"), []byte("-----BEGIN PGP NOTHING-----"), 1)
	if got := signatureState(t, Open(cut, reader, alice().email)); got != model.SignatureBad {
		t.Error(got)
	}
}

func TestEncryptedMessagesFollowRFC3156AndDecrypt(t *testing.T) {
	raw := plainMessage(alice().email, bob().email)
	sealed := protect(t, raw, Protection{Sign: alice().unlocked, EncryptTo: []*PublicKey{bob().public(), alice().public()}})
	s := string(sealed)
	if strings.Contains(s, secretWord) || strings.Contains(s, "text/plain") {
		t.Error("something is left in the clear")
	}
	if !strings.Contains(s, "Subject: Plans\r\n") {
		t.Error("the subject is gone")
	}
	m, _ := mailparse.Parse(sealed)
	ct := m.Root().ContentType()
	if protocol, _ := ct.Param("protocol"); !ct.Is("multipart", "encrypted") || protocol != "application/pgp-encrypted" {
		t.Error(ct)
	}
	p := parts(t, sealed)
	if len(p) != 2 || !p[0].ContentType().Is("application", "pgp-encrypted") || !p[1].ContentType().Is("application", "octet-stream") {
		t.Fatal("wrong parts")
	}
	if !strings.Contains(s, "\r\n-----END PGP MESSAGE-----\r\n--lm-pgp-") || strings.Contains(strings.ReplaceAll(s, "\r\n", ""), "\n") {
		t.Error("wrong line breaks")
	}
	if strings.TrimSpace(string(p[0].Decoded())) != "Version: 1" || !bytes.HasPrefix(p[1].Decoded(), []byte("-----BEGIN PGP MESSAGE-----")) {
		t.Error("wrong contents")
	}
	if !IsEncrypted(sealed) || !IsMIMEEncrypted(sealed) || !HasPGP(sealed) {
		t.Error("not told to be encrypted")
	}

	// Bob decrypts and sees Alice's signature.
	opened := Open(sealed, reading(bob(), true, alice()), alice().email)
	if decryptionState(t, opened) != model.Decrypted || !opened.Info.Encrypted || opened.Info.Inline || opened.Info.Error != nil {
		t.Fatal(opened.Info)
	}
	if got := signatureState(t, opened); got != model.SignatureVerified {
		t.Error(got)
	}
	if !bytes.Contains(opened.Raw, []byte("Subject: Plans\r\n")) {
		t.Error("the outer headers are gone")
	}
	shown, _ := mailparse.Parse(opened.Raw)
	if text, _ := shown.FirstText(); text != "The "+secretWord+" meets at noon.\r\n-- \r\nAlice\r\n" {
		t.Errorf("%q", text)
	}

	// Alice reads her own Sent copy.
	own := Open(sealed, reading(alice(), true), alice().email)
	if decryptionState(t, own) != model.Decrypted || signatureState(t, own) != model.SignatureUnknownKey {
		t.Error(own.Info)
	}

	// Locked: nothing decrypted, the key to unlock is named.
	locked := Open(sealed, reading(bob(), false, alice()), alice().email)
	if decryptionState(t, locked) != model.DecryptionLocked || !slices.Equal(locked.Info.Keys, []string{bob().public().Fingerprint()}) || locked.Raw != nil {
		t.Error(locked.Info)
	}

	// Not for Mallory.
	other := Open(sealed, reading(mallory(), true, alice()), alice().email)
	if decryptionState(t, other) != model.DecryptionNoKey || other.Raw != nil {
		t.Error(other.Info)
	}

	// Encrypted without a signature.
	unsigned := protect(t, raw, Protection{EncryptTo: []*PublicKey{bob().public()}})
	opened = Open(unsigned, reading(bob(), true, alice()), alice().email)
	if decryptionState(t, opened) != model.Decrypted || opened.Info.Signature != nil {
		t.Error(opened.Info)
	}
}

func TestHiddenRecipientsAreNotNamed(t *testing.T) {
	raw := plainMessage(alice().email, "someone@example.com")
	sealed := protect(t, raw, Protection{EncryptTo: []*PublicKey{alice().public()}, Hidden: []*PublicKey{bob().public()}})
	if got := decryptionState(t, Open(sealed, reading(bob(), true), alice().email)); got != model.Decrypted {
		t.Error(got)
	}
	// The one who is hidden may have several keys, and the right one locked.
	several := reading(mallory(), true)
	several.Own = append(several.Own, reading(bob(), false).Own...)
	if o := Open(sealed, several, alice().email); decryptionState(t, o) != model.DecryptionLocked || !slices.Equal(o.Info.Keys, []string{bob().public().Fingerprint()}) {
		t.Error(o.Info)
	}
	message, err := readEnvelope(parts(t, sealed)[1].Decoded())
	if err != nil || len(message.recipients) != 2 {
		t.Fatal(message, err)
	}
	if message.recipients[0].keyID != alice().public().KeyIDs()[1] || message.recipients[1].keyID != hiddenRecipient {
		t.Error("Bcc keys are to be anonymous")
	}
	// Alone they would leave the message as it is, for everybody to read.
	if out, err := Protect(raw, Protection{Hidden: []*PublicKey{bob().public()}}); err == nil || out != nil {
		t.Error("sent in the clear")
	}
}

// block is an armored message to somebody, signed when signer is not nil.
func block(t *testing.T, text string, to *PublicKey, signer *SecretKey) string {
	t.Helper()
	data, err := encrypt([]byte(text), Protection{Sign: signer, EncryptTo: []*PublicKey{to}})
	if err != nil {
		t.Fatal(err)
	}
	armored, err := enarmor(typeMessage, data)
	if err != nil {
		t.Fatal(err)
	}
	return armored
}

func inlineMail(from, body string) []byte {
	return []byte("From: " + from + "\r\nTo: " + bob().email + "\r\nSubject: Inline\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + body)
}

func TestInlineBlocksDecryptAndVerify(t *testing.T) {
	// An inline encrypted and signed block, as older clients send.
	armored := string(toCRLF([]byte(block(t, "The "+secretWord+" is inline.\r\n", bob().public(), alice().unlocked))))
	raw := inlineMail(alice().email, "Hello Bob,\r\n\r\n"+armored+"\r\nBye\r\n")
	if !IsEncrypted(raw) || IsMIMEEncrypted(raw) {
		t.Error("not told to be encrypted inline")
	}
	opened := Open(raw, reading(bob(), true, alice()), alice().email)
	if !opened.Info.Encrypted || !opened.Info.Inline || decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
		t.Fatal(opened.Info)
	}
	if want := "Hello Bob,\r\n\r\nThe " + secretWord + " is inline.\n\r\n\r\nBye\r\n"; *opened.InlineText != want {
		t.Errorf("%q", *opened.InlineText)
	}
	locked := Open(raw, reading(bob(), false, alice()), alice().email)
	if decryptionState(t, locked) != model.DecryptionLocked || locked.InlineText != nil {
		t.Error(locked.Info)
	}

	// Text of a program that did not say it was Latin-1.
	raw = inlineMail(alice().email, block(t, "Ol\xe1, \xe9\xe8!", bob().public(), nil))
	if got, want := *Open(raw, reading(bob(), true), "").InlineText, "Ol\uFFFD, \uFFFD\uFFFD!\n"; got != want {
		t.Errorf("%q", got)
	}
}

func TestAttachmentsTravelInsideTheEncryptedPart(t *testing.T) {
	name := secretWord + ".bin"
	raw := []byte("From: " + alice().email + "\r\nTo: " + bob().email + "\r\nSubject: Files\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"b1\"\r\n\r\n" +
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nSee attached.\r\n" +
		"--b1\r\nContent-Type: application/octet-stream; name=\"" + name + "\"\r\nContent-Disposition: attachment; filename=\"" + name + "\"\r\n" +
		"Content-Transfer-Encoding: base64\r\n\r\nAAECAw==\r\n--b1--\r\n")
	sealed := protect(t, raw, Protection{Sign: alice().unlocked, EncryptTo: []*PublicKey{bob().public()}})
	if bytes.Contains(sealed, []byte(secretWord)) {
		t.Error("file names are to be hidden too")
	}
	shown := Open(sealed, reading(bob(), true, alice()), alice().email).Raw
	p := parts(t, shown)
	if len(p) != 2 || !bytes.Contains(p[0].Decoded(), []byte("See attached.")) || !bytes.Equal(p[1].Decoded(), []byte{0, 1, 2, 3}) {
		t.Fatal("wrong parts")
	}
	if got, _ := p[1].ContentType().Param("name"); got != name {
		t.Error(got)
	}
}

func TestSignedEntitiesInsideEncryptionAreChecked(t *testing.T) {
	// RFC 3156 section 6.1: sign first (multipart/signed), then encrypt.
	signed := protect(t, plainMessage(alice().email, bob().email), Protection{Sign: alice().unlocked})
	sealed := protect(t, signed, Protection{EncryptTo: []*PublicKey{bob().public()}})
	opened := Open(sealed, reading(bob(), true, alice()), alice().email)
	if decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
		t.Error(opened.Info)
	}
}

func TestTheSignatureOfAnEmptyTextIsChecked(t *testing.T) {
	// Whether the blank line after the fields belongs to the text or to the
	// boundary depends on what comes after it.
	const fields = "Content-Type: text/plain\r\n"
	for between, signed := range map[string]string{
		"\r\n":             fields,
		"\r\n\r\n":         fields + "\r\n",
		"\r\n\r\n\r\n":     fields + "\r\n\r\n",
		"\r\n--\r\n":       fields + "\r\n--",
		"\r\nhello\r\n":    fields + "\r\nhello",
		"\r\n\r\n--b2\r\n": fields + "\r\n\r\n--b2",
	} {
		s, err := sign([]byte(signed), alice().unlocked.primary.PrivateKey)
		if err != nil {
			t.Fatal(err)
		}
		var data bytes.Buffer
		if err := s.Serialize(&data); err != nil {
			t.Fatal(err)
		}
		armored, err := enarmor(typeSignature, data.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		raw := []byte("From: alice@lowmail.test\r\nContent-Type: multipart/signed; protocol=\"application/pgp-signature\"; boundary=\"sep\"\r\n\r\n" +
			"--sep\r\n" + fields + between + "--sep\r\nContent-Type: application/pgp-signature\r\n\r\n" + armored + "\r\n--sep--\r\n")
		for _, raw := range [][]byte{raw, bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))} {
			if got := signatureState(t, Open(raw, reading(bob(), true, alice()), alice().email)); got != model.SignatureVerified {
				t.Errorf("%q: %s", between, got)
			}
		}
	}
}

func TestAutocryptHeadersCarryTheKey(t *testing.T) {
	keyData, err := alice().public().Minimal(alice().email)
	if err != nil {
		t.Fatal(err)
	}
	field := AutocryptHeader(alice().email, true, keyData)
	for line := range strings.Lines(field) {
		if len(strings.TrimRight(line, "\r\n")) > 78 {
			t.Error("not folded:", line)
		}
	}
	value := strings.ReplaceAll(strings.TrimPrefix(field, "Autocrypt:"), "\r\n", "")
	found, ok := PickAutocrypt([]string{value}, alice().email)
	if !ok || !found.PreferEncrypt {
		t.Fatal(found, ok)
	}
	key, err := ReadPublicKey(found.KeyData)
	if err != nil || key.Fingerprint() != alice().public().Fingerprint() || !key.CanEncrypt() {
		t.Error(key, err)
	}
	if _, ok := PickAutocrypt([]string{value}, "someone@else.test"); ok {
		t.Error("only the sender's own header counts")
	}
	if _, ok := PickAutocrypt([]string{value, value}, alice().email); ok {
		t.Error("of several headers none counts")
	}

	// Outgoing mail carries it outside the protected part.
	raw := plainMessage(alice().email, bob().email)
	out := protect(t, raw, Protection{Sign: alice().unlocked, Autocrypt: field})
	if !bytes.HasPrefix(out, []byte("Autocrypt: addr=alice@lowmail.test; prefer-encrypt=mutual; keydata=")) {
		t.Error("the header is not first")
	}
	plain := protect(t, raw, Protection{Autocrypt: field})
	if string(plain) != field+string(raw) {
		t.Error("the message changed")
	}
	if !strings.Contains(strings.ReplaceAll(string(plain), "\r\n ", ""), base64.StdEncoding.EncodeToString(keyData)) {
		t.Error("the key is not in the header")
	}
}

func TestProtectSaysWhatIsMissing(t *testing.T) {
	raw := plainMessage(alice().email, bob().email)
	expired := readKeyFile(t, "xena.pub.asc")
	_, err := Protect(raw, Protection{EncryptTo: []*PublicKey{bob().public(), expired}})
	if want := "The key " + expired.Fingerprint() + " cannot encrypt."; err == nil || err.Error() != want {
		t.Error(err)
	}
	wantKind(t, err, apperr.Invalid)
	// A locked key is not to sign, whatever the caller thought.
	for _, p := range []Protection{{Sign: alice().locked}, {Sign: alice().locked, EncryptTo: []*PublicKey{bob().public()}}} {
		_, err := Protect(raw, p)
		wantKind(t, err, apperr.Internal)
	}
}

func TestSettingsThatAreMissingHaveTheirDefault(t *testing.T) {
	for text, want := range map[string]Settings{
		`{}`: {Autocrypt: true, AutoLockMinutes: 15},
		`{"signAll":true,"autocrypt":false,"preferEncrypt":true,"autoLockMinutes":0}`: {SignAll: true, PreferEncrypt: true},
		`{"signAll":true,"autocrypt":null,"autoLockMinutes":null}`:                    {SignAll: true, Autocrypt: true, AutoLockMinutes: 15},
		`null`: {Autocrypt: true, AutoLockMinutes: 15},
	} {
		var got Settings
		if err := json.Unmarshal([]byte(text), &got); err != nil || got != want {
			t.Errorf("%s: %+v %v", text, got, err)
		}
	}
	if err := json.Unmarshal([]byte(`{"autoLockMinutes":-1}`), new(Settings)); err == nil {
		t.Error("a time before now is taken")
	}
	b, _ := json.Marshal(DefaultSettings())
	if string(b) != `{"signAll":false,"autocrypt":true,"preferEncrypt":false,"autoLockMinutes":15}` {
		t.Error(string(b))
	}
}

func TestKeysAreNotInWhatIsPrinted(t *testing.T) {
	seed := alice().unlocked.primary.PrivateKey.PrivateKey
	ring := new(Keyring)
	ring.Insert("x", alice().unlocked, 0)
	for _, v := range []any{alice().unlocked, OwnKey{Unlocked: alice().unlocked}, ring, &Context{Own: []OwnKey{{Unlocked: alice().unlocked}}}} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
			text := fmt.Sprintf(format, v)
			if strings.Contains(text, "PrivateKey") || strings.Contains(text, fmt.Sprintf("%v", seed)) {
				t.Errorf("%T with %s: %s", v, format, text)
			}
		}
	}
	if got := ring.String(); got != "Keyring{unlocked: 1}" {
		t.Error(got)
	}
}
