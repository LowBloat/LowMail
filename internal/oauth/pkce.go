package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
)

// RandomToken is n random bytes from the operating system's generator, as
// base64url without padding: only unreserved characters (RFC 3986), so the
// value can go in a URL, a cookie or a PKCE verifier as it is.
func RandomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// newVerifier makes a PKCE code verifier: 32 random bytes, 43 characters
// (the shortest RFC 7636 allows, with 256 bits of entropy).
func newVerifier() string { return RandomToken(32) }

// challenge is the S256 code challenge of a verifier.
func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// same compares two secrets in time that does not depend on where they
// differ.
func same(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
