// Package address checks e-mail addresses and takes their domains apart.
package address

import (
	"net/netip"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// Validate refuses what cannot be an e-mail address (local@domain).
func Validate(email string) error {
	invalid := apperr.NewInvalid("Invalid e-mail address: " + email)
	at := strings.LastIndexByte(email, '@')
	if at < 0 || !utf8.ValidString(email) {
		return invalid
	}
	if !validLocal(email[:at]) || !validDomain(email[at+1:]) {
		return invalid
	}
	return nil
}

func validLocal(local string) bool {
	if local == "" || len(local) > 64 {
		return false
	}
	if len(local) >= 2 && local[0] == '"' && local[len(local)-1] == '"' {
		escaped := false
		for _, c := range local[1 : len(local)-1] {
			switch {
			case c < ' ' && c != '\t' || c == 0x7f:
				return false
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				return false
			}
		}
		return !escaped
	}
	for atom := range strings.SplitSeq(local, ".") {
		if atom == "" {
			return false
		}
		for _, c := range atom {
			if !atomChar(c) {
				return false
			}
		}
	}
	return true
}

func atomChar(c rune) bool {
	return c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
		strings.ContainsRune("!#$%&'*+-/=?^_`{|}~", c)
}

func validDomain(domain string) bool {
	if strings.HasPrefix(domain, "[") && strings.HasSuffix(domain, "]") {
		literal := strings.TrimPrefix(domain[1:len(domain)-1], "IPv6:")
		_, err := netip.ParseAddr(literal)
		return err == nil
	}
	if ascii, err := idna.Lookup.ToASCII(domain); err == nil {
		domain = ascii
	}
	if domain == "" || len(domain) > 254 {
		return false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c == '-' || c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
				return false
			}
		}
	}
	return true
}

// DomainOf is the domain of an e-mail address, lower-cased; false when it
// has none.
func DomainOf(email string) (string, bool) {
	at := strings.LastIndexByte(email, '@')
	if at < 0 {
		return "", false
	}
	domain := strings.TrimRight(strings.TrimSpace(email[at+1:]), ">")
	domain = strings.ToLower(strings.TrimRight(domain, "."))
	return domain, domain != ""
}

// secondLevel are the labels under which country-code domains are registered.
var secondLevel = []string{
	"ac", "adv", "art", "blog", "co", "com", "edu", "eng", "go", "gob", "gouv", "gov", "ind", "inf", "ltd", "med",
	"mil", "ne", "net", "nic", "nom", "or", "org", "plc", "sch",
}

// RegistrableDomain is the part of a host name an organisation registers
// (mail.example.com -> example.com, www.example.com.br -> example.com.br).
func RegistrableDomain(host string) string {
	host = strings.ToLower(strings.TrimRight(strings.TrimSpace(host), "."))
	if strings.HasPrefix(host, "[") {
		return host
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	labels := strings.FieldsFunc(host, func(r rune) bool { return r == '.' })
	n := len(labels)
	if n <= 2 {
		return strings.Join(labels, ".")
	}
	keep := 2
	if len(labels[n-1]) == 2 && slices.Contains(secondLevel, labels[n-2]) {
		keep = 3
	}
	return strings.Join(labels[n-keep:], ".")
}
