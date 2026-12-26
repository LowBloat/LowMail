package oauth

import (
	"encoding/json/v2"
	"fmt"
	"strings"
)

// Mechanism is a SASL mechanism that carries an OAuth access token: Google's
// and Microsoft's XOAUTH2 or the standard OAUTHBEARER (RFC 7628). Both send
// the token in the first message; a refusal comes back as a challenge holding
// a JSON error, which the client answers with a dummy message before the
// server's final NO. Its text is its name on the wire.
type Mechanism string

const (
	XOAuth2     Mechanism = "XOAUTH2"
	OAuthBearer Mechanism = "OAUTHBEARER"
)

// PickMechanism chooses for a server that offers these mechanisms (names as
// it announced them): OAUTHBEARER when offered, else XOAUTH2.
func PickMechanism(offered []string) (Mechanism, bool) {
	var picked Mechanism
	for _, name := range offered {
		if strings.EqualFold(name, string(OAuthBearer)) {
			return OAuthBearer, true
		}
		if strings.EqualFold(name, string(XOAuth2)) {
			picked = XOAuth2
		}
	}
	return picked, picked != ""
}

// InitialResponse is the first message, before base64.
func (m Mechanism) InitialResponse(user, token, host string, port uint16) []byte {
	if m == OAuthBearer {
		// The GS2 authorization identity escapes "," and "=" (RFC 5801).
		user = strings.NewReplacer("=", "=3D", ",", "=2C").Replace(user)
		return fmt.Appendf(nil, "n,a=%s,\x01host=%s\x01port=%d\x01auth=Bearer %s\x01\x01", user, host, port, token)
	}
	return fmt.Appendf(nil, "user=%s\x01auth=Bearer %s\x01\x01", user, token)
}

// AfterError is what the client sends after an error challenge: an empty
// response for XOAUTH2, %x01 for OAUTHBEARER (RFC 7628, section 3.2.3).
func (m Mechanism) AfterError() []byte {
	if m == OAuthBearer {
		return []byte{1}
	}
	return nil
}

// SASLError is the JSON error of a refused token (RFC 7628, section 3.2.2;
// Google and Microsoft send the same shape with XOAUTH2).
type SASLError struct {
	Status string `json:"status"`
	Scope  string `json:"scope"`
}

// ParseSASLError reads a decoded challenge; nil when it is not such an
// error.
func ParseSASLError(challenge []byte) *SASLError {
	var e SASLError
	if !strings.HasPrefix(strings.TrimSpace(string(challenge)), "{") || json.Unmarshal(challenge, &e) != nil {
		return nil
	}
	return &e
}

// IsScope reports that the token lacks a permission the server needs
// (insufficient_scope, HTTP 403).
func (e *SASLError) IsScope() bool {
	return e.Status == "403" || strings.EqualFold(e.Status, "insufficient_scope")
}
