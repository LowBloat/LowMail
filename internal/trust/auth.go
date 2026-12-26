package trust

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/model"
)

// authHeader is one Authentication-Results header (RFC 8601).
type authHeader struct {
	// authservID is empty when the server leaves it out.
	authservID string
	results    []methodResult
}

type methodResult struct {
	// method is spf, dkim, dmarc, ... (lowercase, without version).
	method string
	// result is empty for values outside RFC 8601.
	result  model.AuthResult
	details []string
}

// stripComments removes (comments), nested or not, outside quoted strings.
func stripComments(s string) string {
	var out strings.Builder
	depth := 0
	quoted, escaped := false, false
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
			if depth == 0 {
				out.WriteRune(r)
			}
		case r == '\\' && (quoted || depth > 0):
			escaped = true
			if depth == 0 {
				out.WriteRune(r)
			}
		case r == '"' && depth == 0:
			quoted = !quoted
			out.WriteRune(r)
		case r == '(' && !quoted:
			depth++
		case r == ')' && !quoted && depth > 0:
			depth--
			if depth == 0 {
				out.WriteByte(' ')
			}
		case depth == 0:
			out.WriteRune(r)
		}
	}
	return out.String()
}

// tightenEquals removes whitespace around "=" outside quoted strings
// (dkim = pass).
func tightenEquals(s string) string {
	var out strings.Builder
	quoted, afterEquals := false, false
	for s != "" {
		space := 0
		if !quoted {
			if space = strings.IndexFunc(s, func(r rune) bool { return !unicode.IsSpace(r) }); space < 0 {
				space = len(s)
			}
		}
		if space > 0 {
			if !afterEquals && !strings.HasPrefix(s[space:], "=") {
				out.WriteString(s[:space])
			}
			s = s[space:]
			afterEquals = false
			continue
		}
		c := s[0]
		if c == '"' {
			quoted = !quoted
		}
		afterEquals = c == '='
		out.WriteByte(c)
		s = s[1:]
	}
	return out.String()
}

// splitUnquoted splits at characters matching sep outside quoted strings;
// empty pieces are dropped.
func splitUnquoted(s string, sep func(rune) bool) []string {
	var parts []string
	add := func(part string) {
		if part = strings.TrimSpace(part); part != "" {
			parts = append(parts, part)
		}
	}
	quoted, start := false, 0
	for i, r := range s {
		if r == '"' {
			quoted = !quoted
		}
		if !quoted && sep(r) {
			add(s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	add(s[start:])
	return parts
}

func parseResult(value string) model.AuthResult {
	switch value = lowerASCII(strings.Trim(value, `"`)); value {
	case "hardfail":
		return model.AuthFail
	case "pass", "fail", "softfail", "neutral", "none", "temperror", "permerror", "policy":
		return model.AuthResult(value)
	}
	return ""
}

// parseAuthHeader reads one header value: authserv-id [version];
// method=result [reason=...] [ptype.property=value ...]; ... Microsoft 365
// leaves the authserv-id out and starts with the first result.
func parseAuthHeader(value string) (authHeader, bool) {
	parts := splitUnquoted(tightenEquals(stripComments(value)), func(r rune) bool { return r == ';' })
	if len(parts) == 0 {
		return authHeader{}, false
	}
	var h authHeader
	if first := strings.Fields(parts[0])[0]; !strings.Contains(first, "=") {
		h.authservID = strings.ToLower(strings.Trim(first, `"`))
		if h.authservID == "" {
			return authHeader{}, false
		}
		parts = parts[1:]
	}
	for _, part := range parts {
		tokens := splitUnquoted(part, unicode.IsSpace)
		method, result, ok := strings.Cut(tokens[0], "=")
		method, _, _ = strings.Cut(method, "/")
		if !ok || method == "" {
			continue
		}
		r := methodResult{method: lowerASCII(method), result: parseResult(result)}
		for _, token := range tokens[1:] {
			if key, v, ok := strings.Cut(token, "="); ok {
				r.details = append(r.details, lowerASCII(key)+"="+strings.Trim(v, `"`))
			}
		}
		h.results = append(h.results, r)
	}
	return h, true
}

// checkedDomain is the domain a check vouches for: smtp.mailfrom (SPF; an
// address or a bare domain, smtp.helo when there is no envelope sender) or
// header.d (DKIM; header.i as a fallback).
func checkedDomain(method string, details []string) string {
	keys := []string{"header.d=", "header.i="}
	if method == "spf" {
		keys = []string{"smtp.mailfrom=", "smtp.helo="}
	}
	for _, key := range keys {
		i := slices.IndexFunc(details, func(d string) bool { return strings.HasPrefix(d, key) })
		if i < 0 {
			continue
		}
		value := details[i][len(key):]
		value = value[strings.LastIndexByte(value, '@')+1:]
		if domain := strings.ToLower(strings.TrimRight(strings.TrimSpace(value), ".")); domain != "" {
			return domain
		}
	}
	return ""
}

// aligned: a check vouches for the From domain (DMARC relaxed alignment: the
// same registrable domain).
func aligned(method string, details []string, fromDomain string) bool {
	from := address.RegistrableDomain(fromDomain)
	return from != "" && address.RegistrableDomain(checkedDomain(method, details)) == from
}

// authSummary reads SPF/DKIM/DMARC from the trusted headers (see the package
// notes); nil when there is nothing to trust. fromDomain is the domain of
// the From address, empty when unknown: without a DMARC pass, a passing SPF
// or DKIM only verifies the sender when it is for that domain.
func authSummary(values, accountDomains []string, fromDomain string) *model.AuthSummary {
	var headers []authHeader
	for _, v := range values {
		if h, ok := parseAuthHeader(v); ok {
			headers = append(headers, h)
		}
	}
	if len(headers) == 0 {
		return nil
	}
	server := headers[0].authservID
	trusted := headers[:1]
	if server != "" {
		org := address.RegistrableDomain(server)
		ours := slices.ContainsFunc(accountDomains, func(d string) bool { return org != "" && address.RegistrableDomain(d) == org })
		if len(headers) > 1 && !ours {
			return nil
		}
		for len(trusted) < len(headers) && headers[len(trusted)].authservID == server {
			trusted = headers[:len(trusted)+1]
		}
	}
	spf, dkim, dmarc := pick(trusted, "spf", fromDomain), pick(trusted, "dkim", fromDomain), pick(trusted, "dmarc", fromDomain)
	if spf == nil && dkim == nil && dmarc == nil {
		return nil
	}
	return &model.AuthSummary{Server: server, Verdict: verdict(spf, dkim, dmarc, fromDomain), SPF: spf, DKIM: dkim, DMARC: dmarc}
}

// pick takes the result of a method from the topmost trusted header that
// reports it; of several DKIM signatures, a passing one for the From domain,
// then any passing one.
func pick(trusted []authHeader, method, fromDomain string) *model.AuthCheck {
	for _, h := range trusted {
		var best *methodResult
		rank := 0
		for i := range h.results {
			r := &h.results[i]
			if r.method != method || r.result == "" {
				continue
			}
			n := 1
			if r.result == model.AuthPass {
				if n = 2; rank < 3 && aligned(method, r.details, fromDomain) {
					n = 3
				}
			}
			if n > rank {
				best, rank = r, n
			}
		}
		if best != nil {
			return &model.AuthCheck{Result: best.result, Details: best.details}
		}
	}
	return nil
}

// verdict sums the checks up. Fail: DMARC failed, or SPF failed (or
// soft-failed) and DKIM failed too. SPF failing with no DKIM signature is
// only partial: forwarded mail soft-fails SPF and small senders often do not
// sign. Pass: DMARC passed, or, with nothing failing and no DMARC policy,
// SPF or DKIM passed for the From domain. A pass for another domain says
// nothing about the From address: anyone can sign their own mail. Anything
// else is partial.
func verdict(spf, dkim, dmarc *model.AuthCheck, fromDomain string) model.AuthVerdict {
	result := func(c *model.AuthCheck) model.AuthResult {
		if c == nil {
			return ""
		}
		return c.Result
	}
	vouches := func(method string, c *model.AuthCheck) bool {
		return result(c) == model.AuthPass && aligned(method, c.Details, fromDomain)
	}
	spfFails := result(spf) == model.AuthFail || result(spf) == model.AuthSoftfail
	dkimFails := result(dkim) == model.AuthFail
	switch {
	case result(dmarc) == model.AuthFail, spfFails && dkimFails:
		return model.VerdictFail
	case result(dmarc) == model.AuthPass:
		return model.VerdictPass
	case spfFails, dkimFails, dmarc != nil && dmarc.Result != model.AuthNone:
		return model.VerdictPartial
	case vouches("spf", spf), vouches("dkim", dkim):
		return model.VerdictPass
	}
	return model.VerdictPartial
}
