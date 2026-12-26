package pgp

import (
	"bytes"
	"compress/flate"
	"crypto"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/ProtonMail/go-crypto/openpgp/s2k"
)

type rawPacket struct {
	tag  uint8
	body []byte
}

func split(t *testing.T, data []byte) (out []rawPacket) {
	t.Helper()
	r := packet.NewOpaqueReader(bytes.NewReader(data))
	for {
		p, err := r.Next()
		if err != nil {
			return out
		}
		out = append(out, rawPacket{p.Tag, p.Contents})
	}
}

func join(packets ...rawPacket) []byte {
	var out bytes.Buffer
	for _, p := range packets {
		if err := writePacket(&out, p.tag, p.body); err != nil {
			panic(err)
		}
	}
	return out.Bytes()
}

func flip(b []byte, at int) []byte {
	b = bytes.Clone(b)
	if at < 0 {
		at += len(b)
	}
	b[at] ^= 0x55
	return b
}

func TestTamperedMessagesAreRefused(t *testing.T) {
	t.Parallel()
	data, err := encrypt([]byte("The "+secretWord+" is safe."), Protection{Sign: alice().unlocked, EncryptTo: []*PublicKey{bob().public()}})
	if err != nil {
		t.Fatal(err)
	}
	reader := reading(bob(), true, alice())
	good := decrypt(data, reader, alice().email)
	if good.state != model.Decrypted || !strings.Contains(string(good.plaintext), secretWord) || good.signature.State != model.SignatureVerified {
		t.Fatal(good)
	}
	const mdc = "IO error: Modification Detection Code error"
	p := split(t, data)
	key, body := p[0], p[1].body
	literal := rawPacket{tagLiteral, append([]byte{'b', 0, 0, 0, 0, 0}, "evil"...)}
	for name, c := range map[string]struct {
		data   []byte
		reason string
	}{
		"end":               {join(key, rawPacket{18, flip(body, -5)}), mdc},
		"middle":            {join(key, rawPacket{18, flip(body, 60)}), mdc},
		"prefix":            {join(key, rawPacket{18, flip(body, 16)}), mdc},
		"cut":               {join(key, rawPacket{18, body[:len(body)-30]}), mdc},
		"nearly nothing":    {join(key, rawPacket{18, body[:5]}), mdc},
		"nothing":           {join(key, rawPacket{18, nil}), ""},
		"version":           {join(key, rawPacket{18, flip(body, 0)}), ""},
		"without the check": {join(key, rawPacket{9, body[1:]}), errNoIntegrity.Error()},
		"session key":       {join(rawPacket{1, flip(key.body, -3)}, p[1]), "missing key"},
		"its point":         {join(rawPacket{1, flip(key.body, 20)}, p[1]), "missing key"},
		"text after":        {join(key, p[1], literal), errTrailing.Error()},
		"text before":       {join(literal, key, p[1]), errNotEncrypted.Error()},
		"twice":             {join(key, p[1], p[1]), errTrailing.Error()},
		"garbage after":     {append(join(key, p[1]), "xxxx"...), ""},
		"no data":           {join(key), errNoMessage.Error()},
		"empty":             {nil, errNoMessage.Error()},
		"cut short":         {data[:len(data)-20], ""},
	} {
		d := decrypt(c.data, reader, alice().email)
		if d.state != model.DecryptionFailed || d.plaintext != nil || d.signature != nil || d.failure == nil {
			t.Errorf("%s: %+v", name, d)
		} else if c.reason != "" && d.failure.Error() != c.reason {
			t.Errorf("%s: %v", name, d.failure)
		}
	}
	// Nothing to decrypt it with is not a failure.
	if d := decrypt(join(p[1]), reader, ""); d.state != model.DecryptionNoKey {
		t.Error(d.state)
	}
	// Markers mean nothing.
	if d := decrypt(join(rawPacket{tagMarker, []byte("PGP")}, key, p[1]), reader, ""); d.state != model.Decrypted {
		t.Error(d.failure)
	}

	// The same for a whole message: nothing of it is shown.
	armored, _ := enarmor(typeMessage, join(key, rawPacket{18, flip(body, 60)}))
	opened := Open(encryptedMail(alice().email, armored), reader, alice().email)
	if decryptionState(t, opened) != model.DecryptionFailed || *opened.Info.Error != mdc || opened.Raw != nil || opened.Info.Signature != nil {
		t.Error(opened.Info)
	}
	opened = Open(inlineMail(alice().email, armored), reader, alice().email)
	if decryptionState(t, opened) != model.DecryptionFailed || opened.InlineText != nil {
		t.Error(opened.Info)
	}
}

func TestPartialLengthsAreRead(t *testing.T) {
	text := strings.Repeat("0123456789 partial lengths\r\n", 200)
	data, err := encrypt([]byte(text), Protection{EncryptTo: []*PublicKey{bob().public()}})
	if err != nil {
		t.Fatal(err)
	}
	p := split(t, data)
	chunked := join(p[0])
	chunked = append(chunked, 0xC0|tagEncryptedMDC)
	body := p[1].body
	for _, power := range []int{9, 10, 9} {
		n := 1 << power
		chunked = append(append(chunked, byte(224+power)), body[:n]...)
		body = body[n:]
	}
	chunked = append(append(chunked, 0xFF, 0, 0, byte(len(body)>>8), byte(len(body))), body...)
	if d := decrypt(chunked, reading(bob(), true), ""); d.state != model.Decrypted || string(d.plaintext) != text {
		t.Error(d.failure)
	}
}

// seal encrypts packets to Bob as they are.
func seal(t *testing.T, inside []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	session := make([]byte, 32)
	err := packet.SerializeEncryptedKeyAEADwithHiddenOption(&out, bob().public().encryptionKeys()[0], packet.CipherAES256, false, session, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	w, err := packet.SerializeSymmetricallyEncrypted(&out, packet.CipherAES256, false, packet.CipherSuite{}, session, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(inside); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func compressed(t *testing.T, data []byte) rawPacket {
	t.Helper()
	var out bytes.Buffer
	out.WriteByte(1) // ZIP
	w, err := flate.NewWriter(&out, flate.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return rawPacket{tagCompressed, out.Bytes()}
}

func literalPacket(text []byte) rawPacket {
	return rawPacket{tagLiteral, append([]byte{'b', 0, 0, 0, 0, 0}, text...)}
}

func TestWhatIsInsideIsLimited(t *testing.T) {
	reader := reading(bob(), true)
	hello := literalPacket([]byte("hello"))
	layers := func(n int) rawPacket {
		p := hello
		for range n {
			p = compressed(t, join(p))
		}
		return p
	}
	for name, c := range map[string]struct {
		inside []byte
		reason string
	}{
		"plain":               {join(hello), ""},
		"compressed":          {join(layers(maxLayers)), ""},
		"padding":             {join(rawPacket{tagPadding, []byte("xx")}, hello, rawPacket{tagMarker, []byte("PGP")}), ""},
		"too many layers":     {join(layers(maxLayers + 1)), errTooManyLayers.Error()},
		"two texts":           {join(hello, hello), errTrailing.Error()},
		"compressed and text": {join(layers(1), hello), errTrailing.Error()},
		"encrypted again":     {seal(t, join(hello)), "unexpected packet type: 1"},
		"no text":             {nil, errNoMessage.Error()},
		"text cut short":      {join(rawPacket{tagLiteral, []byte{'b', 9, 'x'}}), errNoMessage.Error()},
		"empty text packet":   {join(rawPacket{tagLiteral, nil}), errNoMessage.Error()},
	} {
		d := decrypt(seal(t, c.inside), reader, "")
		if c.reason == "" && (d.state != model.Decrypted || string(d.plaintext) != "hello") {
			t.Error(name, d.failure)
		}
		if c.reason != "" && (d.state != model.DecryptionFailed || d.failure.Error() != c.reason || d.plaintext != nil) {
			t.Error(name, d)
		}
	}
	// Announced signatures that are not there.
	announced := rawPacket{tagOnePass, []byte{3, 0, 8, 22, 1, 2, 3, 4, 5, 6, 7, 8, 1}}
	if d := decrypt(seal(t, join(announced, hello)), reader, ""); d.signature == nil || d.signature.State != model.SignatureBad {
		t.Error("a missing signature is not told")
	}
}

func TestCompressionBombsAreRefused(t *testing.T) {
	t.Parallel()
	reader := reading(bob(), true)
	for _, c := range []struct {
		size int
		want model.Decryption
	}{{maxPlaintext, model.Decrypted}, {maxPlaintext + 1, model.DecryptionFailed}, {2 * maxPlaintext, model.DecryptionFailed}} {
		bomb := seal(t, join(compressed(t, join(literalPacket(make([]byte, c.size))))))
		if len(bomb) > maxPlaintext/50 {
			t.Fatal("no bomb")
		}
		d := decrypt(bomb, reader, "")
		if d.state != c.want || c.want == model.DecryptionFailed && d.failure != errTooLarge {
			t.Error(c.size, d.state, d.failure)
		}
	}
}

func TestThousandsOfRecipientsCostLittle(t *testing.T) {
	// Each of them for Bob, with a session key that does not fit the data.
	good := split(t, seal(t, join(literalPacket([]byte("hello")))))
	other, err := encrypt([]byte("x"), Protection{Hidden: []*PublicKey{bob().public()}, EncryptTo: []*PublicKey{alice().public()}})
	if err != nil {
		t.Fatal(err)
	}
	message, err := readEnvelope(join(good...))
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := readEnvelope(other)
	if err != nil {
		t.Fatal(err)
	}
	keys := []*SecretKey{bob().unlocked}
	right := message.recipients[0]
	if out, err := message.open(keys); err != nil || out == nil {
		t.Fatal(err)
	}
	message.recipients = nil
	for range maxDataTries {
		message.recipients = append(message.recipients, wrong.recipients[1])
	}
	message.recipients = append(message.recipients, right)
	if _, err := message.open(keys); err != errMDC {
		t.Error("the data was decrypted again and again:", err)
	}
}

func TestTheSenderInsideDoesNotCount(t *testing.T) {
	// Mallory signs as herself, and names Alice as the sender inside.
	entity := "From: Alice <alice@lowmail.test>\r\nReply-To: eve@example.com\r\nSubject: The real\r\n subject\r\n" +
		"Content-Type: text/plain\r\n\r\nhello\r\n"
	outer := []byte("From: mallory@example.com\r\nSubject: ...\r\nContent-Type: x/y\r\n\r\n")
	if got, want := string(synthesize(outer, []byte(entity))),
		"From: mallory@example.com\r\nSubject: The real\r\n subject\r\nContent-Type: text/plain\r\n\r\nhello\r\n"; got != want {
		t.Errorf("%q", got)
	}
	for inner, want := range map[string]string{
		"Content-Type: text/plain\n\nhi\n": "From: mallory@example.com\r\nSubject: ...\r\nContent-Type: text/plain\n\r\nhi\n",
		"\r\nhi":                           "From: mallory@example.com\r\nSubject: ...\r\n\r\nhi",
		"just words\n\nand more":           "From: mallory@example.com\r\nSubject: ...\r\n\r\njust words\n\nand more",
		"":                                 "From: mallory@example.com\r\nSubject: ...\r\n\r\n",
	} {
		if got := string(synthesize(outer, []byte(inner))); got != want {
			t.Errorf("%q: %q", inner, got)
		}
	}
}

func TestNewerFormatsAreRead(t *testing.T) {
	// Version 6 keys, and messages with authenticated encryption (RFC 9580).
	c := &packet.Config{V6Keys: true, Algorithm: packet.PubKeyAlgoEd25519, DefaultCipher: packet.CipherAES256, AEADConfig: &packet.AEADConfig{}}
	entity, err := openpgp.NewEntity("Vera", "", "vera@lowmail.test", c)
	if err != nil {
		t.Fatal(err)
	}
	var message, detached, stored bytes.Buffer
	w, err := openpgp.Encrypt(&message, []*openpgp.Entity{entity}, entity, nil, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(gnupgEntity)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := openpgp.ArmoredDetachSign(&detached, entity, strings.NewReader(gnupgEntity), c); err != nil {
		t.Fatal(err)
	}
	lock := func(memory uint32) string {
		c := *c
		c.S2KConfig = &s2k.Config{S2KMode: s2k.Argon2S2K, Argon2Config: &s2k.Argon2Config{Memory: memory, NumberOfPasses: 1, DegreeOfParallelism: 1}}
		if err := entity.EncryptPrivateKeys([]byte(passphrase), &c); err != nil {
			t.Fatal(err)
		}
		stored.Reset()
		if err := entity.SerializePrivateWithoutSigning(&stored, nil); err != nil {
			t.Fatal(err)
		}
		text, err := enarmor(typeSecret, stored.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	armored := lock(8 * 1024)
	locked, err := ReadSecretKey(armored)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := locked.Armor(); err != nil || again != armored {
		t.Error("the key changed on its way", err)
	}
	_, err = locked.Unlock("not the passphrase")
	wantKind(t, err, apperr.Auth)
	vera, err := locked.Unlock(passphrase)
	if err != nil {
		t.Fatal(err)
	}
	ctx := contextOf([]*SecretKey{vera}, vera.Public())
	text, _ := enarmor(typeMessage, message.Bytes())
	opened := Open(encryptedMail("vera@lowmail.test", text), ctx, "vera@lowmail.test")
	if decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
		t.Error(opened.Info)
	}
	if got := signatureState(t, Open(signedMail("vera@lowmail.test", gnupgEntity, detached.String()), ctx, "vera@lowmail.test")); got != model.SignatureVerified {
		t.Error(got)
	}
	data := message.Bytes()
	for _, bad := range [][]byte{flip(data, -5), flip(data, -40), data[:len(data)-16]} {
		if d := decrypt(bad, ctx, ""); d.state != model.DecryptionFailed || d.plaintext != nil {
			t.Error("a tampered message was decrypted")
		}
	}
	// What LowMail itself writes with such a key.
	raw := protect(t, plainMessage("vera@lowmail.test", "vera@lowmail.test"), Protection{Sign: vera, EncryptTo: []*PublicKey{vera.Public()}})
	opened = Open(raw, ctx, "vera@lowmail.test")
	if decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
		t.Error(opened.Info)
	}

	// A passphrase that costs terabytes of memory to try.
	p := split(t, stored.Bytes())
	public, err := keyBody(vera.Public().primary)
	if err != nil {
		t.Fatal(err)
	}
	// After the usage and four bytes about what follows: the method, its salt,
	// the passes, the threads and the memory.
	at := len(public) + 5 + 1 + 16
	if !bytes.Equal(p[0].body[at:at+3], []byte{1, 1, 13}) { // 8 MiB
		t.Fatal("no Argon2 parameters")
	}
	for _, c := range []struct {
		passes, threads, memory byte
		fine                    bool
	}{
		{1, 4, 21, true}, {3, 4, 16, true}, {32, 32, 21, true}, // RFC 9106's two, and the most
		{1, 1, 31, false}, {1, 4, 22, false}, {33, 4, 16, false}, {3, 33, 16, false},
	} {
		copy(p[0].body[at:], []byte{c.passes, c.threads, c.memory})
		armored, err := enarmor(typeSecret, join(p...))
		if err != nil {
			t.Fatal(err)
		}
		_, err = ReadSecretKey(armored)
		if c.fine && err != nil {
			t.Error(c, err)
		}
		if !c.fine {
			wantKind(t, err, apperr.Invalid)
			if detail := apperr.From(err).Detail; detail != errPassphraseCost.Error() {
				t.Error(c, detail)
			}
		}
	}
}

func TestLongKeysOfTheNewestKindsAreRead(t *testing.T) {
	// Their public parts are longer than the longest RSA key.
	for _, algorithm := range []packet.PublicKeyAlgorithm{packet.PubKeyAlgoMldsa65Ed25519, packet.PubKeyAlgoMldsa87Ed448} {
		entity, err := openpgp.NewEntity("Quinn", "", "quinn@lowmail.test", &packet.Config{V6Keys: true, Algorithm: algorithm})
		if err != nil {
			t.Fatal(err)
		}
		var data bytes.Buffer
		if err := entity.SerializePrivateWithoutSigning(&data, nil); err != nil {
			t.Fatal(err)
		}
		armored, err := enarmor(typeSecret, data.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		key, err := ReadSecretKey(armored)
		if err != nil {
			t.Fatal(algorithm, err)
		}
		// Protected and back, as when it is imported.
		if key, err = key.Lock(passphrase); err != nil {
			t.Fatal(err)
		}
		if armored, err = key.Armor(); err != nil {
			t.Fatal(err)
		}
		if key, err = ReadSecretKey(armored); err != nil {
			t.Fatal(err)
		}
		if key, err = key.Unlock(passphrase); err != nil {
			t.Fatal(err)
		}
		raw := protect(t, plainMessage("quinn@lowmail.test", "quinn@lowmail.test"), Protection{Sign: key, EncryptTo: []*PublicKey{key.Public()}})
		opened := Open(raw, contextOf([]*SecretKey{key}, key.Public()), "quinn@lowmail.test")
		if decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
			t.Error(algorithm, opened.Info)
		}
	}
}

// unsignedStatement is a certification that does not say who made it, by an
// algorithm with two numbers. It is not a good one.
func unsignedStatement(algorithm byte) rawPacket {
	body := []byte{4, byte(packet.SigTypePositiveCert), algorithm, 8, 0, 6, 5, 2, 0x60, 0, 0, 1, 0, 0, 1, 2}
	number := bytes.Repeat([]byte{0x77}, 20)
	return rawPacket{tagSignature, appendMPI(appendMPI(body, number), number)}
}

func TestKeysThatTakeLongToCheckAreRefused(t *testing.T) {
	// A key comes with any message, in its Autocrypt header.
	id := rawPacket{tagUserID, []byte("Mallory <mallory@example.com>")}
	dsaKey := func(p, q int) rawPacket {
		number := func(bits int) []byte { return bytes.Repeat([]byte{0xD5}, bits/8) }
		body := []byte{4, 0x60, 0, 0, 0, byte(packet.PubKeyAlgoDSA)}
		for _, bits := range []int{p, q, p, p} {
			body = appendMPI(body, number(bits))
		}
		return rawPacket{tagPublicKey, body}
	}
	for _, c := range []struct {
		p, q int
		want error
	}{{4096, 256, nil}, {4096, 65528, errKeyTooLong}, {4096, 264, errKeyTooLong}, {4104, 256, errKeyTooLong}} {
		parts, err := splitKeys(join(dsaKey(c.p, c.q), id, unsignedStatement(byte(packet.PubKeyAlgoDSA))))
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = readKey(parts[0], &effort{file: maxKeyEffort})
		if c.want == nil && err != nil || c.want != nil && err != (packetError{c.want}) {
			t.Errorf("DSA %d/%d: %v", c.p, c.q, err)
		}
	}

	// The secret half is computed with only after that.
	body := []byte{4, 0x60, 0, 0, 0, byte(packet.PubKeyAlgoElGamal)}
	for range 3 {
		body = appendMPI(body, bytes.Repeat([]byte{0xD5}, maxKeyBits/8+1))
	}
	body = append(body, 0, 0, 1, 1, 0, 2) // unprotected, the number 1 and the sum
	if _, _, err := readKeyPacket(component{tag: tagSecretSubkey, body: body}); err != errKeyTooLong {
		t.Error("ElGamal:", err)
	}

	// Signatures that each take long.
	_, data, _, err := dearmor(readFile(t, "gnupg/keys/bernd.pub.asc"))
	if err != nil {
		t.Fatal(err)
	}
	bernd := split(t, data)[:3]
	each := checkingEffort(readKeyFile(t, "bernd.pub.asc").primary)
	repeated := func(p []rawPacket, n int) []byte {
		return join(append(slices.Clone(p), slices.Repeat(p[len(p)-1:], n-1)...)...)
	}
	if each < 100 {
		t.Fatal("a brainpool key is said to be fast:", each)
	}
	if key, err := ReadPublicKey(repeated(bernd, 20)); err != nil || len(key.users[0].signatures) != 20 {
		t.Error("an old key is refused:", err)
	}
	if keys, err := ReadPublicKeys(repeated(bernd, maxKeyEffort/each+1)); err != nil || len(keys) != 0 {
		t.Error("the key is taken:", keys, err)
	}
	// Those that are not good are no different.
	unsigned := append(slices.Clone(bernd), unsignedStatement(byte(packet.PubKeyAlgoECDSA)))
	left := effort{file: maxKeyEffort}
	parts, err := splitKeys(repeated(unsigned, maxKeyEffort/each+1))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := readKey(parts[0], &left); err != errTooManySigs {
		t.Error("the key is taken:", err)
	}
	// Nor are many keys instead of one, where only one is asked for.
	many := bytes.Repeat(repeated(append(unsigned, rawPacket{tagSignature, flip(bernd[2].body, -3)}), 1), 100)
	left = effort{file: maxKeyEffort}
	if parts, err = splitKeys(many); err != nil || len(parts) != 100 {
		t.Fatal(len(parts), err)
	}
	last := error(nil)
	for _, p := range parts {
		_, _, last = readKey(p, &left)
	}
	if last != errTooManySigs {
		t.Error("the limit is for each key only:", last)
	}

	// Checked with the subkey too: its own word is in the binding.
	entity, err := openpgp.NewEntity("Mallory", "", "mallory@example.com", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	if err := entity.AddSigningSubkey(&packet.Config{Algorithm: packet.PubKeyAlgoECDSA, Curve: packet.CurveBrainpoolP256}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := entity.Serialize(&out); err != nil {
		t.Fatal(err)
	}
	if key, err := ReadPublicKey(out.Bytes()); err != nil || !slices.ContainsFunc(key.subkeys, func(s subkey) bool { return s.signs() }) {
		t.Fatal("the subkey does not sign", err)
	}
	if keys, err := ReadPublicKeys(repeated(split(t, out.Bytes()), maxKeyEffort/each+1)); err != nil || len(keys) != 0 {
		t.Error("the key is taken:", keys, err)
	}
}

func TestSecretPartsAreOnlyLookedAtWhenAskedFor(t *testing.T) {
	_, data, _, err := dearmor(readFile(t, "gnupg/keys/nora.sec.asc"))
	if err != nil {
		t.Fatal(err)
	}
	p := split(t, data)
	for i := range p {
		if p[i].tag == tagSecretKey || p[i].tag == tagSecretSubkey {
			p[i].body = flip(p[i].body, -1)
		}
	}
	armored, err := enarmor(typeSecret, join(p...))
	if err != nil {
		t.Fatal(err)
	}
	want := readKeyFile(t, "nora.sec.asc").KeyIDs()
	for _, data := range [][]byte{[]byte(armored), join(p...)} {
		if key, err := ReadPublicKey(data); err != nil || !slices.Equal(key.KeyIDs(), want) {
			t.Error("the public part is not read", err)
		}
	}
	_, err = ReadSecretKey(armored)
	if wantKind(t, err, apperr.Invalid); err != nil && !strings.HasPrefix(err.Error(), "No OpenPGP secret key was found.") {
		t.Error(err)
	}
}

func TestSecretSubkeysWithoutABindingAreLeftOut(t *testing.T) {
	// Nothing says that it belongs to the key, which is good without it.
	_, data, _, err := dearmor(readFile(t, "gnupg/keys/nora.sec.asc"))
	if err != nil {
		t.Fatal(err)
	}
	p := split(t, data)
	last := len(p) - 1
	if p[last-1].tag != tagSecretSubkey || p[last].tag != tagSignature {
		t.Fatal("another order of packets")
	}
	read := func(p []rawPacket) (*SecretKey, error) {
		armored, err := enarmor(typeSecret, join(p...))
		if err != nil {
			t.Fatal(err)
		}
		return ReadSecretKey(armored)
	}
	key, err := read(p[:last])
	if err != nil || key.Public().CanEncrypt() || len(key.subkeys) != 0 || key.Public().Fingerprint() != readKeyFile(t, "nora.sec.asc").Fingerprint() {
		t.Error("the key is not read without it", err)
	}
	// A binding that is wrong is another matter.
	p[last].body = flip(p[last].body, -3)
	_, err = read(p)
	if wantKind(t, err, apperr.Invalid); err != nil && !strings.HasPrefix(err.Error(), "The key's signatures are not valid.") {
		t.Error(err)
	}
}

func TestGnuPGsOwnAuthenticatedEncryptionIsChecked(t *testing.T) {
	t.Parallel()
	c := gnupgContext()
	_, data, _, err := dearmor(readFile(t, "gnupg/encrypted/gnupg-ocb.asc"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{flip(data, -5), flip(data, -40), flip(data, -100)} {
		if d := decrypt(bad, c, ""); d.state != model.DecryptionFailed || d.plaintext != nil {
			t.Error("a tampered message was decrypted")
		}
	}
}

func TestKeysThatWereTamperedWithAreRefused(t *testing.T) {
	_, data, _, err := dearmor(readFile(t, "gnupg/keys/cora.pub.asc"))
	if err != nil {
		t.Fatal(err)
	}
	// Key, user id, its signatures by the key and by somebody else, subkey,
	// its binding.
	p := split(t, data)
	if len(p) != 6 {
		t.Fatal(len(p))
	}
	key, id, own, others, sub, binding := p[0], p[1], p[2], p[3], p[4], p[5]
	if s, err := readSignature(own.body); err != nil || s.issuerID() != readKeyFile(t, "cora.pub.asc").KeyIDs()[0] {
		own, others = others, own
	}
	eve := rawPacket{tagUserID, []byte("Eve <eve@lowmail.test>")}
	for name, c := range map[string]struct {
		data   []byte
		emails int
		can    bool
	}{
		"as it is":               {join(p...), 1, true},
		"only by others":         {join(key, id, others, sub, binding), 0, true},
		"without a signature":    {join(key, id, sub, binding), 0, true},
		"without a user id":      {join(key, sub, binding), 0, true},
		"another user id":        {join(key, id, own, eve, sub, binding), 1, true},
		"another one's word":     {join(key, id, own, rawPacket{2, flip(others.body, -3)}, sub, binding), 1, true},
		"no subkey":              {join(key, id, own), 1, false},
		"subkey without binding": {join(key, id, own, sub), 1, false},
		"unreadable signature":   {join(key, id, own, rawPacket{2, []byte("x")}, sub, binding), 1, true},
		"unknown subkey":         {join(key, id, own, rawPacket{14, []byte{4, 0, 0, 0, 0, 99}}, binding, sub, binding), 1, true},
	} {
		k, err := ReadPublicKey(c.data)
		if err != nil || len(k.Emails()) != c.emails || k.CanEncrypt() != c.can {
			t.Error(name, k, err)
		}
	}
	for name, data := range map[string][]byte{
		"changed signature": join(key, id, rawPacket{2, flip(own.body, -3)}, sub, binding),
		"changed binding":   join(key, id, own, sub, rawPacket{2, flip(binding.body, -3)}),
		"changed user id":   join(key, eve, own, sub, binding),
		"changed subkey":    join(key, id, own, rawPacket{14, flip(sub.body, -9)}, binding),
	} {
		if keys, err := ReadPublicKeys(data); err != nil || len(keys) != 0 {
			t.Error(name, keys, err)
		}
		_, err := ReadPublicKey(data)
		if err == nil || err.Error() != "No OpenPGP public key was found." {
			t.Error(name, err)
		}
	}
}

func TestNobodyCanClaimAnotherOnesSubkey(t *testing.T) {
	sam := readKeyFile(t, "sam.sec.asc")
	i := slices.IndexFunc(sam.subkeys, func(s subkey) bool { return s.signs() })
	signing := sam.subkeys[i].key
	id := keyIDHex(signing.KeyId)
	if len(sam.signingKeys(id)) != 1 || len(sam.signingKeys(sam.KeyIDs()[0])) != 1 {
		t.Error("the subkey does not sign")
	}
	for j, s := range sam.subkeys {
		if j != i && len(sam.signingKeys(keyIDHex(s.key.KeyId))) != 0 {
			t.Error("a subkey that is not for signing signs")
		}
	}

	// Mallory binds it to her own key. Sam's subkey did not agree to it.
	claim := func(sign bool) []byte {
		primary := mallory().unlocked.primary.PrivateKey
		binding := &packet.Signature{
			Version: 4, SigType: packet.SigTypeSubkeyBinding, PubKeyAlgo: primary.PubKeyAlgo, Hash: crypto.SHA256,
			CreationTime: time.Now(), IssuerKeyId: &primary.KeyId, FlagsValid: true, FlagSign: sign, FlagEncryptStorage: !sign,
		}
		if err := binding.SignKey(signing, primary, config()); err != nil {
			t.Fatal(err)
		}
		out := bytes.NewBuffer(mustMinimal(t, mallory()))
		if err := errors.Join(signing.Serialize(out), binding.Serialize(out)); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	if keys, err := ReadPublicKeys(claim(true)); err != nil || len(keys) != 0 {
		t.Error("the claim was believed", keys, err)
	}
	claimed, err := ReadPublicKey(claim(false))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(claimed.KeyIDs(), id) || len(claimed.signingKeys(id)) != 0 {
		t.Error("the subkey signs for Mallory")
	}
	signed := signedMail(mallory().email, gnupgEntity, string(readFile(t, "gnupg/signed/sam.asc")))
	if got := signatureState(t, Open(signed, contextOf(nil, claimed), mallory().email)); got != model.SignatureBad {
		t.Error("Sam's signature counts as Mallory's:", got)
	}
	if got := signatureState(t, Open(signed, contextOf(nil, claimed, sam), "sam@lowmail.test")); got != model.SignatureVerified {
		t.Error("the claim hides the real key:", got)
	}
}

func mustMinimal(t *testing.T, p *party) []byte {
	t.Helper()
	b, err := p.public().Minimal(p.email)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestKeyFilesOfAllKinds(t *testing.T) {
	gina := string(readFile(t, "gnupg/keys/gina.sec.asc"))
	cora := string(readFile(t, "gnupg/keys/cora.pub.asc"))
	for name, c := range map[string]struct {
		text string
		n    int
	}{
		"two blocks":        {cora + gina, 2},
		"text around":       {"\ufeffHello,\n\nmy key:\n" + cora + "\nBye", 1},
		"CRLF":              {strings.ReplaceAll(cora, "\n", "\r\n"), 1},
		"one without end":   {cora[:300] + "\n" + gina, 1},
		"a damaged one too": {strings.Replace(cora, "-----END PGP PUBLIC", "-----NO PGP PUBLIC", 1) + gina, 1},
		"another block too": {strings.ReplaceAll(cora, "PUBLIC KEY BLOCK", "MESSAGE") + gina, 1},
		"a damaged one":     {cora[:300], 0},
	} {
		keys, err := ReadPublicKeys([]byte(c.text))
		if err != nil || len(keys) != c.n {
			t.Error(name, len(keys), err)
		}
	}
	const unread, noSecret = "The key could not be read.", "No OpenPGP secret key was found. Paste the whole block, from BEGIN to END."
	for _, c := range []struct{ text, public, secret, detail string }{
		{"", unread, noSecret, ""},
		{"  \n ", unread, noSecret, "not enough bytes in buffer: armor header"},
		{"not a key", unread, noSecret, "not enough bytes in buffer: armor header"},
		{strings.ReplaceAll(cora, "PUBLIC KEY BLOCK", "MESSAGE"), unread, noSecret, "unexpected block type: PGP MESSAGE"},
		{strings.Repeat("x", maxKeyBytes+1), "The key file is too large.", "The key file is too large.", ""},
	} {
		_, err := ReadPublicKeys([]byte(c.text))
		if err == nil || err.Error() != c.public || c.detail != "" && apperr.From(err).Detail != c.detail {
			t.Errorf("%.20q: %v %q", c.text, err, apperr.From(err).Detail)
		}
		_, err = ReadSecretKey(c.text)
		if err == nil || err.Error() != c.secret || c.detail != "" && apperr.From(err).Detail != c.detail {
			t.Errorf("%.20q: %v %q", c.text, err, apperr.From(err).Detail)
		}
	}
	_, err := ReadSecretKey(cora)
	if err == nil || err.Error() != noSecret || apperr.From(err).Detail != "unexpected block type: PGP PUBLIC KEY BLOCK" {
		t.Error(err)
	}
	if key, err := ReadSecretKey(cora + "\n" + gina); err != nil || key.Public().UserID() != "Gina Ed <gina@lowmail.test>" {
		t.Error("the secret key after a public one is not found", err)
	}
	if key, err := ReadSecretKey(cora[:300] + "\n" + gina); err != nil || key.Public().UserID() != "Gina Ed <gina@lowmail.test>" {
		t.Error("the secret key after a public one without end is not found", err)
	}
	if _, err := ReadSecretKey(gina[:300]); err == nil || err.Error() != noSecret {
		t.Error(err)
	}
}

// FuzzOpen looks for messages and keys that crash the reader.
func FuzzOpen(f *testing.F) {
	bobs, alices := bob(), alice()
	raw := plainMessage(alices.email, bobs.email)
	both := Protection{Sign: alices.unlocked, EncryptTo: []*PublicKey{bobs.public()}}
	for _, p := range []Protection{both, {Sign: alices.unlocked}} {
		message, err := Protect(raw, p)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(message)
	}
	message, err := encrypt(raw, both)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(message)
	key, err := bobs.public().Minimal(bobs.email)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(key)
	secret, err := bobs.locked.Armor()
	if err != nil {
		f.Fatal(err)
	}
	f.Add([]byte(secret))
	for _, name := range []string{"ralf.sec", "dora.sec", "nina.sec", "una.pub"} {
		armored, err := os.ReadFile("testdata/gnupg/keys/" + name + ".asc")
		if err != nil {
			f.Fatal(err)
		}
		_, key, _, err := dearmor(armored)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(key)
	}
	for _, name := range []string{"ralf-ripemd160", "dora", "nina"} {
		signature, err := os.ReadFile("testdata/gnupg/signed/" + name + ".asc")
		if err != nil {
			f.Fatal(err)
		}
		f.Add(signedMail("x@lowmail.test", gnupgEntity, string(signature)))
	}
	reader := reading(bobs, true, alices)
	var known []KnownKey
	for _, k := range append(gnupg(), alices.locked) {
		known = append(known, KnownKey{k.Public(), "import"})
	}
	// Every signature is tried with every key.
	reader.Lookup = func([]string) []KnownKey { return known }
	f.Fuzz(func(t *testing.T, data []byte) {
		if o := Open(data, reader, alices.email); o.Raw != nil && *o.Info.Decryption != model.Decrypted {
			t.Error("shows what was not decrypted")
		}
		decrypt(data, reader, alices.email)
		readContent(data, 0)
		signatures(data)
		if keys, err := ReadPublicKeys(data); err == nil {
			for _, k := range keys {
				k.Facts()
				if _, err := k.Armor(); err != nil {
					t.Error(err)
				}
			}
		}
		if k, err := ReadSecretKey(string(data)); err == nil && k.FullyLocked() {
			if _, err := k.Armor(); err != nil {
				t.Error(err)
			}
		}
	})
}

func TestAuthenticatedEncryptionWithOddParameters(t *testing.T) {
	// The sender picks the session key too, of any length.
	for _, tag := range []uint8{tagEncryptedMDC, tagEncryptedGnuPG} {
		for cipher := range uint8(15) {
			for mode := range uint8(6) {
				for _, chunk := range []uint8{0, 6, 16, 17, 40, 56, 57, 58, 64, 255} {
					body := append([]byte{1, cipher, mode, chunk}, make([]byte, 100)...)
					if tag == tagEncryptedMDC {
						body[0] = 2
					}
					for _, size := range []int{0, 8, 16, 24, 32} {
						for _, n := range []int{4, 20, 36, 60, len(body)} {
							p := &packet.OpaquePacket{Tag: tag, Contents: body[:n]}
							if out, err := openData(p, cipher, make([]byte, size)); err == nil || out != nil {
								t.Fatal("zeros were decrypted", tag, cipher, mode, chunk, size)
							}
						}
					}
				}
			}
		}
	}
}
