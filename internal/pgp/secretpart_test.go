package pgp

import (
	"bytes"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// The files in testdata/protection are one key, protected in the ways of older
// programs; GnuPG and LowMail 0.3 read them too (0.3 only some of them).
var oldProtections = []string{
	"twofish-ripemd160", "camellia256-sha512", "blowfish-salted", "3des-md5-simple", "idea-only", "aes256-only",
}

func TestOldProtectionsUnlock(t *testing.T) {
	t.Parallel()
	public := readKeyFile(t, "nora.sec.asc")
	for _, name := range oldProtections {
		stored := string(readFile(t, "protection/"+name+".sec.asc"))
		locked, err := ReadSecretKey(stored)
		if err != nil {
			t.Fatal(name, err)
		}
		if !locked.FullyLocked() || locked.Public().Fingerprint() != public.Fingerprint() || !locked.Public().CanEncrypt() {
			t.Error(name, "is read wrong")
		}
		if again, err := locked.Armor(); err != nil {
			t.Error(name, err)
		} else if _, b, _, _ := dearmor([]byte(again)); true {
			if _, a, _, _ := dearmor([]byte(stored)); !bytes.Equal(a, b) {
				t.Error(name, "changed on its way")
			}
		}
		_, err = locked.Unlock("not the passphrase")
		wantKind(t, err, apperr.Auth)
		// Not unlocked yet, it neither signs nor decrypts.
		if _, err := Protect([]byte("\r\n"), Protection{Sign: locked}); err == nil {
			t.Error(name, "signs while it is locked")
		}
		nora, err := locked.Unlock(gnupgPassphrase)
		if err != nil {
			t.Error(name, err)
			continue
		}
		raw := protect(t, plainMessage("nora@lowmail.test", "nora@lowmail.test"), Protection{Sign: nora, EncryptTo: []*PublicKey{public}})
		opened := Open(raw, contextOf([]*SecretKey{nora}, public), "nora@lowmail.test")
		if decryptionState(t, opened) != model.Decrypted || signatureState(t, opened) != model.SignatureVerified {
			t.Error(name, opened.Info)
		}
	}
}

func TestDamagedProtectionsAreRefused(t *testing.T) {
	t.Parallel()
	_, data, _, err := dearmor(readFile(t, "protection/twofish-ripemd160.sec.asc"))
	if err != nil {
		t.Fatal(err)
	}
	p := split(t, data)
	key, err := ReadSecretKey(string(readFile(t, "protection/twofish-ripemd160.sec.asc")))
	if err != nil {
		t.Fatal(err)
	}
	public, err := keyBody(key.Public().primary)
	if err != nil {
		t.Fatal(err)
	}
	read := func(body []byte) (*SecretKey, error) {
		text, err := enarmor(typeSecret, join(append([]rawPacket{{tagSecretKey, body}}, p[1:]...)...))
		if err != nil {
			t.Fatal(err)
		}
		return ReadSecretKey(text)
	}
	// Cut anywhere it is refused, or does not unlock.
	for n := len(public); n < len(p[0].body); n++ {
		if key, err := read(p[0].body[:n]); err == nil {
			_, err = key.Unlock(gnupgPassphrase)
			wantKind(t, err, apperr.Auth)
		}
	}
	for at, name := range []string{"usage", "cipher", "mode", "hash"} {
		body := bytes.Clone(p[0].body)
		body[len(public)+at] = 99
		_, err := read(body)
		wantKind(t, err, apperr.Invalid)
		if err == nil {
			t.Error("an unknown", name, "is taken")
		}
	}
}
