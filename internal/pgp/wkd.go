package pgp

import (
	"context"
	"crypto/sha1"
	"encoding/base32"
	"net/url"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
)

// maxWKDAnswer: a key directory's answer larger than this is refused.
const maxWKDAnswer = 512 * 1024

// zBase32 (RFC 6189 section 5.1.6) is how a Web Key Directory names keys.
var zBase32 = base32.NewEncoding("ybndrfg8ejkmcpqxot1uwisza345h769").WithPadding(base32.NoPadding)

// formEscape is for the two characters that url.QueryEscape does not write like
// a browser's form (application/x-www-form-urlencoded).
var formEscape = strings.NewReplacer("%2A", "*", "~", "%7E")

// WKDURLs are the two addresses where the domain of an e-mail address
// publishes its key (Web Key Directory, draft-koch-openpgp-webkey-service):
// the advanced one first, then the direct one.
func WKDURLs(email string) ([]string, error) {
	email = strings.TrimSpace(email)
	at := strings.LastIndexByte(email, '@')
	if at <= 0 || at == len(email)-1 || strings.ContainsAny(email[at+1:], `/\?#:@ `) {
		return nil, apperr.NewInvalid("Invalid e-mail address.")
	}
	local, domain := email[:at], netx.LowerASCII(email[at+1:])
	hash := sha1.Sum([]byte(netx.LowerASCII(local)))
	name := zBase32.EncodeToString(hash[:]) + "?l=" + formEscape.Replace(url.QueryEscape(local))
	urls := []string{
		"https://openpgpkey." + domain + "/.well-known/openpgpkey/" + domain + "/hu/" + name,
		"https://" + domain + "/.well-known/openpgpkey/hu/" + name,
	}
	for i, u := range urls {
		parsed, err := netx.ParseURL(u)
		if err != nil {
			return nil, apperr.NewInvalid("Invalid e-mail address.")
		}
		urls[i] = parsed.String()
	}
	return urls, nil
}

// FetchWKD asks the domain of an e-mail address for its key; found is false
// when it publishes none. The guard keeps the request to public HTTPS
// addresses, also after redirects and in name lookups.
func FetchWKD(ctx context.Context, email string, guard netx.Guard) (key []byte, found bool, err error) {
	urls, err := WKDURLs(email)
	if err != nil {
		return nil, false, err
	}
	return fetchFrom(ctx, urls, guard)
}

func fetchFrom(ctx context.Context, urls []string, guard netx.Guard) ([]byte, bool, error) {
	var failure error
	answered := false
	for _, u := range urls {
		body, _, err := netx.GetPublic(ctx, u, guard, maxWKDAnswer)
		switch {
		case err != nil:
			failure = err
		case len(body) > 0:
			return body, true, nil
		default:
			answered = true
		}
	}
	// A domain without the advanced name is normal: a failure only counts when
	// no address answered at all.
	if answered {
		return nil, false, nil
	}
	return nil, false, failure
}
