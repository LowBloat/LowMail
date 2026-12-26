package wire

import (
	"bytes"
	"encoding/base64"
	"strings"
	"unicode/utf8"
)

// DecodeBase64 decodes what a client sent in an authentication, without its
// white space.
func DecodeBase64(text []byte) ([]byte, bool) {
	text = bytes.Join(bytes.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(asciiSpace, r) }), nil)
	out, err := base64.StdEncoding.Strict().DecodeString(string(text))
	return out, err == nil
}

// EncodeBase64 is for challenges, and for attachments.
func EncodeBase64(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

// DecodePlain reads the response of the mechanism PLAIN (RFC 4616), in base64.
func DecodePlain(text []byte) (user, password string, ok bool) {
	raw, ok := DecodeBase64(text)
	if !ok {
		return "", "", false
	}
	// The first part is who to act as, which nobody here needs.
	parts := bytes.Split(raw, []byte{0})
	if len(parts) != 3 || !utf8.Valid(parts[1]) || !utf8.Valid(parts[2]) {
		return "", "", false
	}
	return string(parts[1]), string(parts[2]), true
}

// TokenMechanism is a SASL mechanism that carries an OAuth access token.
type TokenMechanism string

const (
	XOAuth2     TokenMechanism = "XOAUTH2"
	OAuthBearer TokenMechanism = "OAUTHBEARER"
)

// ParseTokenMechanism is false for the name of any other mechanism.
func ParseTokenMechanism(name string) (TokenMechanism, bool) {
	for _, m := range []TokenMechanism{XOAuth2, OAuthBearer} {
		if EqualFold(name, string(m)) {
			return m, true
		}
	}
	return "", false
}

// Decode reads the first message of the client, in base64.
func (m TokenMechanism) Decode(text []byte) (user, token string, ok bool) {
	raw, ok := DecodeBase64(text)
	if !ok || !utf8.Valid(raw) {
		return "", "", false
	}
	if m == OAuthBearer {
		return decodeOAuthBearer(string(raw))
	}
	return decodeXOAuth2(string(raw))
}

// decodeXOAuth2 reads "user=<user>^Aauth=Bearer <token>^A^A".
func decodeXOAuth2(raw string) (user, token string, ok bool) {
	hasUser, hasToken := false, false
	for field := range strings.SplitSeq(raw, "\x01") {
		if u, found := strings.CutPrefix(field, "user="); found {
			user, hasUser = u, true
		} else if auth, found := strings.CutPrefix(field, "auth="); found {
			token, hasToken = bearer(auth)
		}
	}
	if !hasUser || !hasToken {
		return "", "", false
	}
	return user, token, true
}

// decodeOAuthBearer reads "n,a=<user>,^A<key>=<value>^A...^Aauth=Bearer
// <token>^A^A" (RFC 7628), where the part before the first ^A names the user.
func decodeOAuthBearer(raw string) (user, token string, ok bool) {
	gs2, rest, _ := strings.Cut(raw, "\x01")
	parts := strings.Split(gs2, ",")
	if len(parts) < 2 || parts[0] != "n" && parts[0] != "y" {
		return "", "", false
	}
	user, ok = strings.CutPrefix(parts[1], "a=")
	if !ok {
		return "", "", false
	}
	user = strings.ReplaceAll(strings.ReplaceAll(user, "=2C", ","), "=3D", "=")
	for field := range strings.SplitSeq(rest, "\x01") {
		if auth, found := strings.CutPrefix(field, "auth="); found {
			token, ok = bearer(auth)
			return user, token, ok
		}
	}
	return "", "", false
}

func bearer(auth string) (token string, ok bool) {
	scheme, token, _ := strings.Cut(auth, " ")
	token = strings.TrimSpace(token)
	return token, EqualFold(scheme, "bearer") && token != ""
}
