package pgp

import (
	"encoding/hex"
	"testing"
)

func unhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCiphersMatchTheirPublishedVectors(t *testing.T) {
	for _, c := range []struct {
		name            string
		id              uint8
		key, plain, out string
	}{
		{"IDEA", 1, "00010002000300040005000600070008", "0000000100020003", "11fbed2b01986de5"},
		{"3DES", 2, "0123456789abcdef23456789abcdef01456789abcdef0123", "6bc1bee22e409f96", "714772f339841d34"},
		{"CAST5", 3, "0123456712345678234567893456789a", "0123456789abcdef", "238b4fe5847e44b2"},
		{"Blowfish", 4, "f0e1d2c3b4a5968778695a4b3c2d1e0f", "fedcba9876543210", "93142887ee3be15c"},
		{"AES-128", 7, "000102030405060708090a0b0c0d0e0f", "00112233445566778899aabbccddeeff", "69c4e0d86a7b0430d8cdb78070b4c55a"},
		{"AES-256", 9, "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f", "00112233445566778899aabbccddeeff", "8ea2b7ca516745bfeafc49904b496089"},
		{"Twofish", 10, "0123456789abcdeffedcba987654321000112233445566778899aabbccddeeff", "00000000000000000000000000000000", "37527be0052334b89f0cfccae87cfa20"},
		{"Camellia-128", 11, "0123456789abcdeffedcba9876543210", "0123456789abcdeffedcba9876543210", "67673138549669730857065648eabe43"},
		{"Camellia-192", 12, "0123456789abcdeffedcba98765432100011223344556677", "0123456789abcdeffedcba9876543210", "b4993401b3e996f84ee5cee7d79b09b9"},
		{"Camellia-256", 13, "0123456789abcdeffedcba987654321000112233445566778899aabbccddeeff", "0123456789abcdeffedcba9876543210", "9acc237dff16d76c20ef7c919e3a7509"},
	} {
		key, plain := unhex(t, c.key), unhex(t, c.plain)
		cipher, err := newCipher(c.id, key)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		out := make([]byte, cipher.BlockSize())
		cipher.Encrypt(out, plain)
		if got := hex.EncodeToString(out); got != c.out {
			t.Errorf("%s: %s, want %s", c.name, got, c.out)
		}
		if _, err := newCipher(c.id, key[1:]); err == nil {
			t.Errorf("%s takes a key that is too short", c.name)
		}
	}
	if _, err := newCipher(0, nil); err == nil {
		t.Error("cipher 0 is plain text")
	}
}
