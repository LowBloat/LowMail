package push

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
)

// tokenLife is how long a token is valid; push services refuse more than 24
// hours.
const tokenLife = 12 * time.Hour

var b64 = base64.RawURLEncoding

// vapid is the server's identity toward push services (RFC 8292): a P-256
// signing key and the short-lived ES256 JWT sent with every push.
type vapid struct {
	key *ecdsa.PrivateKey
	// pkcs8 is the private key as it is stored (DER).
	pkcs8 []byte
	// public is the public key as browsers take it (applicationServerKey):
	// the uncompressed point, base64url without padding.
	public string
}

func newVapid() (*vapid, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("could not generate the VAPID key: %w", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("could not generate the VAPID key: %w", err)
	}
	return parseVapid(pkcs8)
}

func parseVapid(pkcs8 []byte) (*vapid, error) {
	invalid := func(err error) (*vapid, error) { return nil, fmt.Errorf("the stored VAPID key is not valid: %w", err) }
	parsed, err := x509.ParsePKCS8PrivateKey(pkcs8)
	if err != nil {
		return invalid(err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return invalid(errors.New("not a P-256 key"))
	}
	point, err := key.ECDH()
	if err != nil {
		return invalid(err)
	}
	return &vapid{key: key, pkcs8: pkcs8, public: b64.EncodeToString(point.PublicKey().Bytes())}, nil
}

// token is a signed token for the push service at audience (the origin of
// the endpoint).
func (v *vapid) token(audience, subject string, now time.Time) (string, error) {
	claims, err := json.Marshal(struct {
		Audience string `json:"aud"`
		Expires  int64  `json:"exp"`
		Subject  string `json:"sub"`
	}{audience, now.Add(tokenLife).Unix(), subject})
	if err != nil {
		return "", err
	}
	input := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`)) + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, digest[:])
	if err != nil {
		return "", err
	}
	// JWS wants the two numbers side by side, not in ASN.1.
	signature := make([]byte, 64)
	r.FillBytes(signature[:32])
	s.FillBytes(signature[32:])
	return input + "." + b64.EncodeToString(signature), nil
}

// authorization is the value of the Authorization header (RFC 8292 section
// 3).
func (v *vapid) authorization(audience, subject string, now time.Time) (string, error) {
	token, err := v.token(audience, subject, now)
	if err != nil {
		return "", err
	}
	return "vapid t=" + token + ", k=" + v.public, nil
}
