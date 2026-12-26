package pgp

import (
	"strings"
	"testing"
)

func TestAutocryptHeadersAreWrittenAndRead(t *testing.T) {
	const key = "\x99\x01\x02key bytes"
	h := AutocryptHeader("Alice@Example.org", true, []byte(key))
	if !strings.HasPrefix(h, "Autocrypt: addr=Alice@Example.org; prefer-encrypt=mutual; keydata=\r\n ") {
		t.Error(h)
	}
	a, ok := ParseAutocrypt(strings.ReplaceAll(strings.TrimPrefix(h, "Autocrypt:"), "\r\n", ""))
	if !ok || a.Addr != "alice@example.org" || !a.PreferEncrypt || string(a.KeyData) != key {
		t.Error(a, ok)
	}
	plain, ok := ParseAutocrypt("addr=bob@example.org; keydata=AQID")
	if !ok || plain.PreferEncrypt || string(plain.KeyData) != "\x01\x02\x03" {
		t.Error(plain, ok)
	}
}

func TestBadAutocryptHeadersAreRefused(t *testing.T) {
	for value, want := range map[string]bool{
		"addr=a@x.org; keydata=AQID; color=blue":               false, // unknown and critical
		"addr=a@x.org; keydata=AQID; _color=blue":              true,
		"ADDR=<A@x.org>; Prefer-Encrypt=MUTUAL;keydata=AQ ID;": true,
		"keydata=AQID":                  false,
		"addr=a@x.org":                  false,
		"addr=a@x.org; keydata=":        false,
		"addr=a; keydata=AQID":          false,
		"addr=a@x.org; keydata=***":     false,
		"addr=a@x.org; keydata=AR==":    false, // bits that are left over
		"addr=a@x.org; keydata=AQID; x": false,
		"":                              false,
	} {
		if _, ok := ParseAutocrypt(value); ok != want {
			t.Errorf("%q: %v", value, ok)
		}
	}
	// Several headers, or one for another address: none taken.
	one, two := "addr=a@x.org; keydata=AQID", "addr=a@x.org; keydata=AQIE"
	for _, c := range []struct {
		values []string
		from   string
		want   bool
	}{
		{[]string{one}, "A@x.org", true},
		{[]string{one, "color=blue"}, " a@x.org ", true},
		{[]string{one, two}, "a@x.org", false},
		{[]string{one}, "b@x.org", false},
		{nil, "a@x.org", false},
	} {
		if _, ok := PickAutocrypt(c.values, c.from); ok != c.want {
			t.Errorf("%q from %s: %v", c.values, c.from, ok)
		}
	}
}
