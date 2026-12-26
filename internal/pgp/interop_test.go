package pgp

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver/pgpdemo"
)

// The files in testdata/lowmail-0.3 are what LowMail 0.3 stored and sent, with
// another OpenPGP library; people have keys and mail like them. Those in
// testdata/gnupg were made with GnuPG 2.4, mostly with --rfc4880; the names say
// how. All keys are for these tests only.

const gnupgPassphrase = "gpg-demo-pass"

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readKeyFile(t *testing.T, name string) *PublicKey {
	t.Helper()
	key, err := ReadPublicKey(readFile(t, "gnupg/keys/"+name))
	if err != nil {
		t.Fatal(name, err)
	}
	return key
}

func unlockFile(t *testing.T, name, passphrase string) *SecretKey {
	t.Helper()
	key, err := ReadSecretKey(string(readFile(t, name)))
	if err != nil {
		t.Fatal(name, err)
	}
	key, err = key.Unlock(passphrase)
	if err != nil {
		t.Fatal(name, err)
	}
	return key
}

// contextOf has unlocked keys and knows public ones.
func contextOf(own []*SecretKey, known ...*PublicKey) *Context {
	c := new(Context)
	for _, k := range own {
		c.Own = append(c.Own, OwnKey{k.Public().Fingerprint(), k.Public().KeyIDs(), k})
	}
	c.Lookup = func(ids []string) (found []KnownKey) {
		for _, k := range known {
			if slices.ContainsFunc(k.KeyIDs(), func(id string) bool { return slices.Contains(ids, id) }) {
				found = append(found, KnownKey{k, "import"})
			}
		}
		return found
	}
	return c
}

// gnupg unlocks the secret keys of the GnuPG files once; that is slow.
var gnupg = sync.OnceValue(func() []*SecretKey {
	var keys []*SecretKey
	for _, name := range []string{"gina", "ralf", "dora", "nina", "sam"} {
		b, err := os.ReadFile("testdata/gnupg/keys/" + name + ".sec.asc")
		if err != nil {
			panic(err)
		}
		key, err := ReadSecretKey(string(b))
		if err == nil {
			key, err = key.Unlock(gnupgPassphrase)
		}
		if err != nil {
			panic(name + ": " + err.Error())
		}
		keys = append(keys, key)
	}
	return keys
})

func gnupgContext() *Context {
	var known []*PublicKey
	for _, k := range gnupg() {
		known = append(known, k.Public())
	}
	return contextOf(gnupg(), known...)
}

func encryptedMail(from, armored string) []byte {
	return []byte("From: " + from + "\r\nTo: bob@lowmail.test\r\nSubject: Test\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/encrypted; protocol=\"application/pgp-encrypted\"; boundary=\"b\"\r\n\r\n" +
		"--b\r\nContent-Type: application/pgp-encrypted\r\n\r\nVersion: 1\r\n\r\n" +
		"--b\r\nContent-Type: application/octet-stream\r\n\r\n" + armored + "\r\n--b--\r\n")
}

func signedMail(from, entity, armored string) []byte {
	return []byte("From: " + from + "\r\nTo: bob@lowmail.test\r\nSubject: Test\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/signed; micalg=pgp-sha256; protocol=\"application/pgp-signature\"; boundary=\"b\"\r\n\r\n" +
		"--b\r\n" + entity + "\r\n--b\r\nContent-Type: application/pgp-signature\r\n\r\n" + armored + "\r\n--b--\r\n")
}

// gnupgEntity is what the GnuPG files have inside.
const gnupgEntity = "Content-Type: text/plain; charset=utf-8\r\n\r\nThe quokka meets at noon.\r\n-- \r\nGina\r\n"

func TestStoredKeysAndMailOfLowMail03(t *testing.T) {
	t.Parallel()
	var keys []*SecretKey
	for _, c := range []struct{ name, fingerprint, userID string }{
		{"alice", "A248E675A638F6E352A692496BF1E7A14B6B1C0F", "Alice Test <alice@lowmail.test>"},
		{"bob", "61B88E7470C09F8AAE1764DDB2595F4E5BF41D30", "Bob <bob@lowmail.test>"},
	} {
		stored := string(readFile(t, "lowmail-0.3/"+c.name+".sec.asc"))
		key, err := ReadSecretKey(stored)
		if err != nil {
			t.Fatal(err)
		}
		facts := key.Public().Facts()
		if !key.FullyLocked() || facts.Fingerprint != c.fingerprint || facts.UserID != c.userID || facts.Algorithm != "Ed25519" || !facts.CanEncrypt {
			t.Error(facts)
		}
		_, err = key.Unlock("not the passphrase")
		wantKind(t, err, apperr.Auth)
		if e := apperr.From(err); e.Message != "Wrong passphrase." || e.Detail != "invalid input" {
			t.Error(e.Message, e.Detail)
		}
		if again, err := key.Armor(); err != nil {
			t.Error(err)
		} else if _, a, _, _ := dearmor([]byte(again)); true {
			if _, b, _, _ := dearmor([]byte(stored)); !bytes.Equal(a, b) {
				t.Error("the key changed on its way")
			}
		}
		keys = append(keys, unlockFile(t, "lowmail-0.3/"+c.name+".sec.asc", passphrase))
	}
	for _, c := range []struct {
		name              string
		encrypted, signed bool
	}{{"signed-and-encrypted", true, true}, {"signed", false, true}, {"encrypted", true, false}} {
		raw := readFile(t, "lowmail-0.3/"+c.name+".eml")
		for _, own := range keys {
			opened := Open(raw, contextOf([]*SecretKey{own}, keys[0].Public()), "alice@lowmail.test")
			if c.encrypted && decryptionState(t, opened) != model.Decrypted {
				t.Fatal(c.name, *opened.Info.Error)
			}
			if c.signed && signatureState(t, opened) != model.SignatureVerified || !c.signed && opened.Info.Signature != nil {
				t.Error(c.name, opened.Info.Signature)
			}
			shown := opened.Raw
			if !c.encrypted {
				shown = raw
			}
			m, _ := mailparse.Parse(shown)
			if text, _ := m.FirstText(); !strings.Contains(text, "The quokka meets at noon.") {
				t.Errorf("%s: %q", c.name, text)
			}
		}
	}
	m, _ := mailparse.Parse(readFile(t, "lowmail-0.3/signed.eml"))
	value, _, _ := bytes.Cut(m.Root().Raw(), []byte("\nFrom:"))
	a, ok := PickAutocrypt([]string{strings.TrimPrefix(string(value), "Autocrypt:")}, "alice@lowmail.test")
	if !ok {
		t.Fatal("no Autocrypt header")
	}
	if minimal, err := keys[0].Public().Minimal("alice@lowmail.test"); err != nil || !bytes.Equal(minimal, a.KeyData) {
		t.Error("the Autocrypt key is another one", err)
	}
}

func TestDemoMailOpens(t *testing.T) {
	t.Parallel()
	key, err := ReadSecretKey(pgpdemo.AliceSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	if key, err = key.Unlock(pgpdemo.Passphrase); err != nil {
		t.Fatal(err)
	}
	from, err := ReadPublicKey([]byte(pgpdemo.BobPublicKey))
	if err != nil {
		t.Fatal(err)
	}
	c := contextOf([]*SecretKey{key}, from)
	open := func(raw string) Opened { return Open([]byte("From: bob@lowmail.test\r\n"+raw), c, "bob@lowmail.test") }
	if o := open(pgpdemo.Encrypted); decryptionState(t, o) != model.Decrypted || signatureState(t, o) != model.SignatureVerified {
		t.Error(o.Info)
	}
	if o := open(pgpdemo.Signed); signatureState(t, o) != model.SignatureVerified {
		t.Error(o.Info)
	}
	if o := open(pgpdemo.Tampered); signatureState(t, o) != model.SignatureBad {
		t.Error(o.Info)
	}
	if o := open("Content-Type: text/plain\r\n\r\n" + pgpdemo.Inline); decryptionState(t, o) != model.Decrypted || o.InlineText == nil {
		t.Error(o.Info)
	}
	value := strings.ReplaceAll(strings.TrimPrefix(pgpdemo.BobAutocrypt, "Autocrypt:"), "\n", "")
	if a, ok := PickAutocrypt([]string{value}, "bob@lowmail.test"); !ok || !a.PreferEncrypt {
		t.Error("the Autocrypt header is not read")
	} else if k, err := ReadPublicKey(a.KeyData); err != nil || k.Fingerprint() != from.Fingerprint() {
		t.Error(err)
	}
}

func TestGnuPGKeysAreRead(t *testing.T) {
	for _, c := range []struct {
		file, userID string
		emails       []string
		algorithm    string
		canEncrypt   bool
		expires      bool
	}{
		{"gina.sec.asc", "Gina Ed <gina@lowmail.test>", []string{"gina@lowmail.test"}, "Ed25519", true, false},
		{"ralf.sec.asc", "Ralf RSA <ralf@lowmail.test>", []string{"ralf@lowmail.test"}, "RSA", true, false},
		{"dora.sec.asc", "Dora DSA <dora@lowmail.test>", []string{"dora@lowmail.test"}, "DSA", true, false},
		{"nina.sec.asc", "Nina NIST <nina@lowmail.test>", []string{"nina@lowmail.test"}, "ECDSA", true, false},
		{"bernd.pub.asc", "Bernd Brainpool <bernd@lowmail.test>", []string{"bernd@lowmail.test"}, "ECDSA", false, false},
		// Expired; with an expired subkey; revoked; for signing only.
		{"xena.pub.asc", "Xena Expired <xena@lowmail.test>", []string{"xena@lowmail.test"}, "Ed25519", false, true},
		{"sue.pub.asc", "Sue Subexpired <sue@lowmail.test>", []string{"sue@lowmail.test"}, "Ed25519", false, false},
		{"rita.pub.asc", "Rita Revoked <rita@lowmail.test>", []string{"rita@lowmail.test"}, "Ed25519", false, false},
		{"rex.pub.asc", "Rex Old <rex@lowmail.test>", []string{"rex@lowmail.test"}, "RSA", false, false},
		// Certified by somebody else, which does not count here.
		{"cora.pub.asc", "Cora Certified <cora@lowmail.test>", []string{"cora@lowmail.test"}, "Ed25519", true, false},
		// Its third user id, una.old@lowmail.test, was revoked.
		{"una.pub.asc", "Una Uids <una@lowmail.test>", []string{"una.work@lowmail.test", "una@lowmail.test"}, "Ed25519", true, false},
	} {
		key := readKeyFile(t, c.file)
		f := key.Facts()
		if f.UserID != c.userID || !slices.Equal(f.Emails, c.emails) || f.Algorithm != c.algorithm || f.CanEncrypt != c.canEncrypt || (f.Expires != nil) != c.expires {
			t.Errorf("%s: %+v", c.file, f)
		}
		armored, err := key.Armor()
		if err != nil {
			t.Fatal(err)
		}
		if again, err := ReadPublicKey([]byte(armored)); err != nil || !slices.Equal(again.KeyIDs(), key.KeyIDs()) || again.UserID() != f.UserID {
			t.Error(c.file, "changed on its way", err)
		}
	}
	una := readKeyFile(t, "una.pub.asc")
	data, err := una.Minimal("Una.Work@lowmail.test")
	if err != nil {
		t.Fatal(err)
	}
	if key, err := ReadPublicKey(data); err != nil || !slices.Equal(key.Emails(), []string{"una.work@lowmail.test"}) || !key.CanEncrypt() {
		t.Error("the smallest key is wrong", err)
	}
}

func TestGnuPGSecretKeysUnlock(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"gina", "gina-cast5", "ralf", "dora", "nina", "sam"} {
		key, err := ReadSecretKey(string(readFile(t, "gnupg/keys/"+name+".sec.asc")))
		if err != nil {
			t.Fatal(name, err)
		}
		if !key.FullyLocked() {
			t.Error(name, "is not locked")
		}
		if name == "gina" {
			_, err = key.Unlock("not the passphrase")
			wantKind(t, err, apperr.Auth)
		}
		if _, err := key.Unlock(gnupgPassphrase); err != nil {
			t.Error(name, err)
		}
	}

	// One without a passphrase opens with none, and gets one.
	nora, err := ReadSecretKey(string(readFile(t, "gnupg/keys/nora.sec.asc")))
	if err != nil || nora.FullyLocked() {
		t.Fatal(err)
	}
	if nora, err = nora.Unlock(""); err != nil {
		t.Fatal(err)
	}
	if nora, err = nora.Lock(passphrase); err != nil || !nora.FullyLocked() {
		t.Fatal(err)
	}
	if _, err := nora.Unlock(passphrase); err != nil {
		t.Error(err)
	}
}

func TestAKeyWithoutItsPrimaryPartWorks(t *testing.T) {
	t.Parallel()
	// The primary key is kept somewhere else; a subkey signs.
	stored := string(readFile(t, "gnupg/keys/sam-dummy.sec.asc"))
	locked, err := ReadSecretKey(stored)
	if err != nil || !locked.FullyLocked() {
		t.Fatal(err)
	}
	if armored, err := locked.Armor(); err != nil {
		t.Error(err)
	} else if again, err := ReadSecretKey(armored); err != nil || !again.primary.Dummy() {
		t.Error("the key changed on its way", err)
	}
	_, err = locked.Unlock("not the passphrase")
	wantKind(t, err, apperr.Auth)
	sam, err := locked.Unlock(gnupgPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	raw := protect(t, plainMessage("sam@lowmail.test", "sam@lowmail.test"), Protection{Sign: sam, EncryptTo: []*PublicKey{sam.Public()}})
	opened := Open(raw, contextOf([]*SecretKey{sam}, sam.Public()), "sam@lowmail.test")
	if decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
		t.Error(opened.Info)
	}
	if *opened.Info.Signature.KeyID == sam.Public().KeyIDs()[0] {
		t.Error("signed with a key that is not there")
	}
}

func TestGnuPGMessagesDecrypt(t *testing.T) {
	c := gnupgContext()
	files, err := filepath.Glob("testdata/gnupg/encrypted/*.asc")
	if err != nil || len(files) < 30 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".asc")
		armored := string(readFile(t, "gnupg/encrypted/"+name+".asc"))
		from := "gina@lowmail.test"
		if signer, ok := strings.CutPrefix(name, "signed-by-"); ok && !strings.Contains(signer, "-") {
			from = signer + "@lowmail.test"
		}
		opened := Open(encryptedMail(from, armored), c, from)
		switch name {
		case "only-signed":
			if decryptionState(t, opened) != model.DecryptionFailed || *opened.Info.Error != "not an encrypted message" || opened.Raw != nil {
				t.Error(name, opened.Info)
			}
			continue
		case "passphrase-only":
			if decryptionState(t, opened) != model.DecryptionNoKey {
				t.Error(name, opened.Info)
			}
			continue
		}
		if decryptionState(t, opened) != model.Decrypted {
			t.Error(name, *opened.Info.Error)
			continue
		}
		if !bytes.HasSuffix(opened.Raw, []byte("Content-Type: text/plain; charset=utf-8\r\n\r\nThe quokka meets at noon.\r\n-- \r\nGina\r\n")) {
			t.Errorf("%s: %q", name, opened.Raw)
		}
		if strings.HasPrefix(name, "signed-") {
			if got := signatureState(t, opened); got != model.SignatureVerified {
				t.Error(name, got)
			}
		} else if opened.Info.Signature != nil {
			t.Error(name, "has a signature")
		}
	}
}

func TestGnuPGSignaturesVerify(t *testing.T) {
	known := []*PublicKey{}
	for _, name := range []string{"gina.sec", "ralf.sec", "dora.sec", "nina.sec", "nora.sec", "sam.sec", "una.pub", "cora.pub", "xena.pub"} {
		known = append(known, readKeyFile(t, name+".asc"))
	}
	c := contextOf(nil, known...)
	for _, name := range []string{
		"gina", "ralf", "dora", "nina", "nora", "sam", "una", "cora",
		"ralf-sha1", "ralf-ripemd160", "ralf-sha224", "ralf-sha384", "ralf-sha512",
		"gina-as-text", "gina-and-dora", "xena-expired-key",
	} {
		who, _, _ := strings.Cut(name, "-")
		armored := string(readFile(t, "gnupg/signed/"+name+".asc"))
		opened := Open(signedMail(who+"@lowmail.test", gnupgEntity, armored), c, who+"@lowmail.test")
		if got := signatureState(t, opened); got != model.SignatureVerified {
			t.Error(name, got)
		}
		opened = Open(signedMail(who+"@lowmail.test", strings.Replace(gnupgEntity, "noon", "nine", 1), armored), c, who+"@lowmail.test")
		if got := signatureState(t, opened); got != model.SignatureBad {
			t.Error(name, "of another text:", got)
		}
		opened = Open(signedMail(who+"@lowmail.test", gnupgEntity, armored), contextOf(nil), who+"@lowmail.test")
		if got := opened.Info.Signature; got.State != model.SignatureUnknownKey || got.KeyID == nil || got.Created == nil || got.Signer != nil {
			t.Error(name, "by nobody known:", got)
		}
	}
	// Both signers count, whoever sent the message.
	both := string(readFile(t, "gnupg/signed/gina-and-dora.asc"))
	if got := signatureState(t, Open(signedMail("dora@lowmail.test", gnupgEntity, both), c, "dora@lowmail.test")); got != model.SignatureVerified {
		t.Error(got)
	}
	// MD5 proves nothing.
	md5 := string(readFile(t, "gnupg/signed/ralf-md5.asc"))
	if got := signatureState(t, Open(signedMail("ralf@lowmail.test", gnupgEntity, md5), c, "ralf@lowmail.test")); got != model.SignatureBad {
		t.Error(got)
	}
	// Una took this address back.
	una := string(readFile(t, "gnupg/signed/una.asc"))
	if got := signatureState(t, Open(signedMail("una.old@lowmail.test", gnupgEntity, una), c, "una.old@lowmail.test")); got != model.SignatureMismatch {
		t.Error(got)
	}
}

func TestOddArmorIsRead(t *testing.T) {
	c := contextOf(nil, readKeyFile(t, "gina.sec.asc"))
	armored := string(readFile(t, "gnupg/signed/gina.asc"))
	lines := strings.Split(strings.TrimSpace(armored), "\n")
	last := len(lines) - 1
	begin, body, sum, end := lines[0], lines[2:last-1], lines[last-1], lines[last]
	if sum[0] != '=' {
		t.Fatal("no checksum")
	}
	join := func(lines ...string) string { return strings.Join(lines, "\n") + "\n" }
	whole := strings.Join(body, "\n")
	binary, err := base64.StdEncoding.DecodeString(strings.Join(body, ""))
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"as it is":        armored,
		"no checksum":     join(begin, "", whole, end),
		"wrong checksum":  join(begin, "", whole, "=AAAA", end),
		"headers":         join(begin, "Version: GnuPG v1", "Comment: a: b", "", whole, sum, end),
		"no blank line":   join(begin, whole, sum, end),
		"one long line":   join(begin, "", strings.Join(body, ""), sum, end),
		"indented":        "  " + strings.ReplaceAll(armored, "\n", "\n  "),
		"trailing blanks": strings.ReplaceAll(armored, "\n", "  \t\n"),
		"text around":     "Hello\n\n" + armored + "\nBye\n",
		"not armored":     string(binary),
		"unknown packets": "\xfe\x01x" + string(binary),
		"a second one":    armored + armored,
	} {
		raw := signedMail("gina@lowmail.test", gnupgEntity, text)
		if got := signatureState(t, Open(raw, c, "gina@lowmail.test")); got != model.SignatureVerified {
			t.Error(name, got)
		}
	}
	for name, text := range map[string]string{
		"nothing":      "",
		"garbage":      "not a signature",
		"no end":       join(begin, "", whole),
		"not base64":   join(begin, "", whole+"!", end),
		"another type": strings.ReplaceAll(armored, "SIGNATURE", "MESSAGE"),
		"cut":          join(begin, "", body[0], end),
	} {
		got := Open(signedMail("gina@lowmail.test", gnupgEntity, text), c, "gina@lowmail.test").Info.Signature
		if *got != *badSignature() {
			t.Error(name, got)
		}
	}
}

func TestClearSignedTexts(t *testing.T) {
	c := contextOf(nil, readKeyFile(t, "gina.sec.asc"), readKeyFile(t, "ralf.sec.asc"))
	signed := string(readFile(t, "gnupg/signed/clear-gina.asc"))
	const text = "Meet at noon.\n- dash\n--\ntrailing\nend\n"
	const hash = "Hash: SHA512\n"
	if !strings.Contains(signed, hash) {
		t.Fatal(signed)
	}
	open := func(body string, from string, c *Context) Opened {
		return Open(inlineMail(from, string(toCRLF([]byte(body)))), c, from)
	}
	for name, body := range map[string]string{
		"as it is":   signed,
		"no hash":    strings.Replace(signed, hash, "", 1),
		"wrong hash": strings.Replace(signed, hash, "Hash: SHA1\n", 1),
		"lower case": strings.Replace(signed, hash, "Hash: sha512\n", 1),
	} {
		opened := open("before\n"+body+"after\n", "gina@lowmail.test", c)
		if signatureState(t, opened) != model.SignatureVerified || !opened.Info.Inline || opened.Info.Encrypted {
			t.Error(name, opened.Info)
		}
		if want := "before\r\n" + text + "\r\nafter\r\n"; opened.InlineText == nil || *opened.InlineText != want {
			t.Errorf("%s: %q", name, *opened.InlineText)
		}
	}
	if got := signatureState(t, open(signed, "gina@lowmail.test", contextOf(nil))); got != model.SignatureUnknownKey {
		t.Error(got)
	}
	if got := signatureState(t, open(signed, "ralf@lowmail.test", c)); got != model.SignatureMismatch {
		t.Error(got)
	}
	if got := signatureState(t, open(strings.Replace(signed, "at noon", "at nine", 1), "gina@lowmail.test", c)); got != model.SignatureBad {
		t.Error(got)
	}
	sha1 := string(readFile(t, "gnupg/signed/clear-ralf-sha1.asc"))
	if got := signatureState(t, open(sha1, "ralf@lowmail.test", c)); got != model.SignatureVerified {
		t.Error(got)
	}
	// Only a Hash header may be there: any other one is shown as if signed.
	// The message is then shown as it came.
	for name, body := range map[string]string{
		"a comment":    strings.Replace(signed, hash, hash+"Comment: I owe you 100\n", 1),
		"no signature": strings.Replace(signed, "\n\n", "\n\n!", 2),
	} {
		opened := open(body, "gina@lowmail.test", c)
		if signatureState(t, opened) != model.SignatureBad || opened.InlineText != nil {
			t.Error(name, opened.Info.Signature, opened.InlineText)
		}
	}
}
