package pushtest

import (
	"crypto/ecdh"
	"encoding/base64"
	"testing"
)

func decode(t *testing.T, text string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The example of RFC 8291, section 5.
func TestDecrypt(t *testing.T) {
	private, err := ecdh.P256().NewPrivateKey(decode(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	if err != nil {
		t.Fatal(err)
	}
	b := Browser{private, decode(t, "BTBZMqHH6r4Tts7J_aSIgg")}
	message := decode(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")
	plain, err := b.Decrypt(message)
	if err != nil || string(plain) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("%q, %v", plain, err)
	}
	// A changed byte, a cut message or the wrong secret is refused.
	altered := append([]byte(nil), message...)
	altered[len(altered)-1] ^= 1
	for _, bad := range [][]byte{altered, message[:len(message)-1], message[:40], message[:10], nil} {
		if _, err := b.Decrypt(bad); err == nil {
			t.Errorf("decrypted %x", bad)
		}
	}
	if _, err := (Browser{private, make([]byte, 16)}).Decrypt(message); err == nil {
		t.Error("decrypted with another secret")
	}
}
