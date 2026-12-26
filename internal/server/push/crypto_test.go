package push

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/server/push/pushtest"
)

func decode(t *testing.T, text string) []byte {
	t.Helper()
	b, err := b64.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RFC 8291, section 5 and appendix A.
const (
	rfcPlaintext = "When I grow up, I want to be a watermelon"
	rfcASPrivate = "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"
	rfcASPublic  = "BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8"
	rfcUAPublic  = "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4"
	rfcSalt      = "DGv6ra1nlYgDCS1FRnbzlw"
	rfcAuth      = "BTBZMqHH6r4Tts7J_aSIgg"
	rfcSecret    = "kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs"
	rfcMessage   = "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPTpK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN"
)

func TestRFC8291Keys(t *testing.T) {
	key, nonce, err := contentKeys(decode(t, rfcSecret), decode(t, rfcAuth), decode(t, rfcUAPublic), decode(t, rfcASPublic), decode(t, rfcSalt))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(key); got != "oIhVW04MRdy2XN9CiKLxTg" {
		t.Errorf("key %s", got)
	}
	if got := b64.EncodeToString(nonce); got != "4h_95klXJ5E_qnoN" {
		t.Errorf("nonce %s", got)
	}
}

func TestRFC8291Message(t *testing.T) {
	private, err := ecdh.P256().NewPrivateKey(decode(t, rfcASPrivate))
	if err != nil {
		t.Fatal(err)
	}
	out, err := encryptWith([]byte(rfcPlaintext), decode(t, rfcUAPublic), decode(t, rfcAuth), private, decode(t, rfcSalt))
	if err != nil {
		t.Fatal(err)
	}
	if got := b64.EncodeToString(out); got != rfcMessage {
		t.Errorf("message %s", got)
	}
}

func TestFreshKeysRoundTrip(t *testing.T) {
	b := pushtest.NewBrowser()
	public := b.Private.PublicKey().Bytes()
	for _, plain := range []string{"", `{"n":1}`, strings.Repeat("a", maxPlaintext)} {
		first, err := encrypt([]byte(plain), public, b.Auth)
		if err != nil {
			t.Fatal(err)
		}
		second, err := encrypt([]byte(plain), public, b.Auth)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(first, second) || bytes.Equal(first[:saltLen], second[:saltLen]) {
			t.Error("the salt and key are not fresh")
		}
		if len(first) > recordSize {
			t.Errorf("%d bytes do not fit a push", len(first))
		}
		if got, err := b.Decrypt(first); err != nil || string(got) != plain {
			t.Errorf("decrypted %q, %v", got, err)
		}
	}
}

func TestBadKeysAndLongMessages(t *testing.T) {
	public := pushtest.NewBrowser().Private.PublicKey().Bytes()
	offCurve := bytes.Clone(public)
	offCurve[64] ^= 1
	if !validPublicKey(public) {
		t.Error("a good key was refused")
	}
	for _, bad := range [][]byte{offCurve, bytes.Repeat([]byte{4}, 65), public[:64], nil, {0}} {
		if validPublicKey(bad) {
			t.Errorf("took %x", bad)
		}
		if _, err := encrypt([]byte("x"), bad, make([]byte, 16)); err != errBadKey {
			t.Errorf("%x: %v", bad, err)
		}
	}
	if _, err := encrypt([]byte("x"), public, make([]byte, 8)); err != errBadKey {
		t.Errorf("short secret: %v", err)
	}
	if _, err := encrypt(make([]byte, maxPlaintext+1), public, make([]byte, 16)); err != errTooLong {
		t.Errorf("long message: %v", err)
	}
}

func TestTokenIsAnES256JWT(t *testing.T) {
	v, err := newVapid()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	// Often enough for a signature whose numbers begin with zeros.
	for range 300 {
		token, err := v.token("https://push.example.net", "mailto:postmaster@example.com", now)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(token, ".")
		if len(parts) != 3 {
			t.Fatal(token)
		}
		var header struct{ Alg, Typ string }
		if err := json.Unmarshal(decode(t, parts[0]), &header, json.MatchCaseInsensitiveNames(true)); err != nil || header.Alg != "ES256" || header.Typ != "JWT" {
			t.Fatalf("header %+v, %v", header, err)
		}
		if got, want := string(decode(t, parts[1])), `{"aud":"https://push.example.net","exp":1700043200,"sub":"mailto:postmaster@example.com"}`; got != want {
			t.Fatalf("claims %s", got)
		}
		// The signature is the 64-byte r||s form JWS uses and checks out
		// against the public key browsers are given.
		signature, public := decode(t, parts[2]), decode(t, v.public)
		if len(signature) != 64 || len(public) != 65 || public[0] != 4 {
			t.Fatalf("signature of %d bytes, key %x", len(signature), public)
		}
		key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), public)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		r, s := new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])
		if !ecdsa.Verify(key, digest[:], r, s) {
			t.Fatal("the signature does not match")
		}
	}
}

func TestStoredKeyComesBack(t *testing.T) {
	v, err := newVapid()
	if err != nil {
		t.Fatal(err)
	}
	again, err := parseVapid(v.pkcs8)
	if err != nil || again.public != v.public {
		t.Fatalf("%v, %v", again, err)
	}
	header, err := v.authorization("https://push.example.net", "mailto:a@b.c", time.Unix(0, 0))
	if err != nil || !strings.HasPrefix(header, "vapid t=") || !strings.HasSuffix(header, ", k="+v.public) {
		t.Errorf("%s, %v", header, err)
	}
	other, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	p384, _ := x509.MarshalPKCS8PrivateKey(other)
	for _, bad := range [][]byte{[]byte("not a key"), nil, p384} {
		if _, err := parseVapid(bad); err == nil || errors.Unwrap(err) == nil {
			t.Errorf("%x: %v", bad, err)
		}
	}
}

// A key made by LowMail 0.3.0: the browsers subscribed to it stay
// subscribed.
func TestKeyOfVersion030(t *testing.T) {
	pkcs8, err := base64.StdEncoding.DecodeString("MIGHAgEAMBMGByqGSM49AgEGCCqGSM49AwEHBG0wawIBAQQgjclwluW1zmCr19XyJdF03e6ul5kgrvbqNCQSxSN/Yd2hRANCAATFDCKj48nC5ieSt2WxfmouqjE32bPF4H9z8DE6qF+B5RJnyaYfgvTROS95Sd34fjBAIOPvxR+ZsOXrC9cB6Qf8")
	if err != nil {
		t.Fatal(err)
	}
	v, err := parseVapid(pkcs8)
	if err != nil {
		t.Fatal(err)
	}
	if want := "BMUMIqPjycLmJ5K3ZbF-ai6qMTfZs8Xgf3PwMTqoX4HlEmfJph-C9NE5L3lJ3fh-MEAg4-_FH5mw5esL1wHpB_w"; v.public != want {
		t.Errorf("public key %s", v.public)
	}
	// Go writes the same bytes, so an older version reads its keys too.
	if again, err := x509.MarshalPKCS8PrivateKey(v.key); err != nil || !bytes.Equal(again, pkcs8) {
		t.Errorf("written as %x, %v", again, err)
	}
}
