package pgp

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
)

func TestKeysAreNamedLikeInTheDraft(t *testing.T) {
	// The example of draft-koch-openpgp-webkey-service section 3.1.
	const joe = "iy9q119eutrkn8s1mk4r39qejnbu3n5q?l=Joe.Doe"
	got, err := WKDURLs("Joe.Doe@Example.ORG")
	if err != nil || !slices.Equal(got, []string{
		"https://openpgpkey.example.org/.well-known/openpgpkey/example.org/hu/" + joe,
		"https://example.org/.well-known/openpgpkey/hu/" + joe,
	}) {
		t.Error(got, err)
	}
	got, err = WKDURLs(" a+b&c=d é@example.org ")
	if err != nil || !strings.HasSuffix(got[1], "?l=a%2Bb%26c%3Dd+%C3%A9") {
		t.Error(got, err)
	}
	got, err = WKDURLs("a*b~c-d_e.f@example.org")
	if err != nil || !strings.HasSuffix(got[1], "?l=a*b%7Ec-d_e.f") {
		t.Error(got, err)
	}
	for _, email := range []string{
		"no-at-sign", "@example.org", "a@", "", "a@evil.example/x", `a@evil.example\x`, "a@evil.example?x", "a@evil.example#x",
		"a@evil.example:8080", "a@evil example",
	} {
		_, err := WKDURLs(email)
		if err == nil || err.Error() != "Invalid e-mail address." {
			t.Errorf("%q: %v", email, err)
		}
	}
	// The @ before the last one belongs to the local part, not to the address.
	if got, err := WKDURLs("a@evil.example@example.org"); err != nil || !strings.HasPrefix(got[1], "https://example.org/") {
		t.Error(got, err)
	}
}

func TestWKDTriesTheAdvancedThenTheDirectAddress(t *testing.T) {
	key, err := bob().public().Minimal(bob().email)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.String())
		switch r.URL.Path {
		case "/key":
			w.Write(key)
		case "/empty":
		case "/broken":
			w.WriteHeader(http.StatusBadGateway)
		case "/large":
			w.Write(make([]byte, maxWKDAnswer+1))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	fetch := func(guard netx.Guard, paths ...string) ([]byte, bool, error) {
		seen = nil
		for i, p := range paths {
			paths[i] = server.URL + p
		}
		return fetchFrom(t.Context(), paths, guard)
	}

	got, found, err := fetch(netx.LocalTest, "/none?l=bob", "/key?l=bob")
	if err != nil || !found || !slices.Equal(got, key) {
		t.Fatal(found, err)
	}
	if !slices.Equal(seen, []string{"/none?l=bob", "/key?l=bob"}) {
		t.Error(seen)
	}
	if k, err := ReadPublicKey(got); err != nil || k.Fingerprint() != bob().public().Fingerprint() {
		t.Error(k, err)
	}
	if _, found, err := fetch(netx.LocalTest, "/key", "/none"); err != nil || !found || len(seen) != 1 {
		t.Error("the second address was asked too", seen, err)
	}

	// Nothing published: no key, no error. One address that fails is normal
	// when the other answers.
	for _, paths := range [][]string{{"/none", "/none"}, {"/empty", "/none"}, {"/broken", "/none"}, {"/none", "/broken"}} {
		if got, found, err := fetch(netx.LocalTest, paths...); err != nil || found || got != nil {
			t.Error(paths, found, err)
		}
	}
	_, _, err = fetch(netx.LocalTest, "/broken", "/broken")
	wantKind(t, err, apperr.Server)
	_, _, err = fetch(netx.LocalTest, "/broken", "/large")
	wantKind(t, err, apperr.TooLarge)

	// The strict guard (the one for real use) refuses plain HTTP and local
	// addresses.
	_, _, err = fetch(netx.Strict, "/key")
	wantKind(t, err, apperr.Invalid)
	if len(seen) != 0 {
		t.Error("the request was sent")
	}
	_, _, err = FetchWKD(t.Context(), "nobody", netx.Strict)
	wantKind(t, err, apperr.Invalid)
}
