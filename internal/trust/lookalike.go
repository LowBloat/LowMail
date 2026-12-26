package trust

import (
	"net/netip"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/trust/weburl"
)

// toASCII is a domain in its ASCII (punycode) form; as given when it has none.
func toASCII(domain string) string {
	domain = strings.ToLower(strings.TrimRight(strings.TrimSpace(domain), "."))
	if ascii := weburl.DomainToASCII(domain); ascii != "" {
		return ascii
	}
	return domain
}

// toUnicode is a domain as it is displayed (punycode decoded).
func toUnicode(domain string) string {
	if decoded := weburl.DomainToUnicode(domain); decoded != "" {
		return decoded
	}
	return domain
}

// confusable gives the ASCII letter a character passes for: digits that look
// like letters, accented Latin letters, and Cyrillic, Greek and Armenian
// homoglyphs.
func confusable(r rune) rune {
	switch r {
	case '0':
		return 'o'
	case '1':
		return 'l'
	case 0xe0, 0xe1, 0xe2, 0xe3, 0xe4, 0xe5, 0x101, 0x103, 0x105, 0x430, 0x3b1:
		return 'a'
	case 0xe7, 0x107, 0x10d, 0x441, 0x3f2:
		return 'c'
	case 0x10f, 0x111, 0x501:
		return 'd'
	case 0xe8, 0xe9, 0xea, 0xeb, 0x113, 0x117, 0x119, 0x11b, 0x435, 0x451, 0x3b5:
		return 'e'
	case 0x11f, 0x261:
		return 'g'
	case 0x4bb:
		return 'h'
	case 0xec, 0xed, 0xee, 0xef, 0x12b, 0x12f, 0x131, 0x269, 0x456, 0x457, 0x3b9:
		return 'i'
	case 0x458, 0x3f3:
		return 'j'
	case 0x43a, 0x3ba:
		return 'k'
	case 0x142, 0x4cf:
		return 'l'
	case 0xf1, 0x144, 0x148, 0x578:
		return 'n'
	case 0xf2, 0xf3, 0xf4, 0xf5, 0xf6, 0xf8, 0x14d, 0x151, 0x43e, 0x3bf, 0x585:
		return 'o'
	case 0x440, 0x3c1:
		return 'p'
	case 0x51b:
		return 'q'
	case 0x15b, 0x15f, 0x161, 0x455:
		return 's'
	case 0x163, 0x165, 0x3c4:
		return 't'
	case 0xf9, 0xfa, 0xfb, 0xfc, 0x16b, 0x16f, 0x171, 0x173, 0x3c5, 0x57d:
		return 'u'
	case 0x3bd:
		return 'v'
	case 0x51d:
		return 'w'
	case 0x445, 0x3c7:
		return 'x'
	case 0xfd, 0xff, 0x443:
		return 'y'
	case 0x17a, 0x17c, 0x17e:
		return 'z'
	}
	if r >= 0xff41 && r <= 0xff5a {
		// Fullwidth Latin letters.
		return r - 0xff41 + 'a'
	}
	return r
}

// skeleton is how a domain reads at a glance: homoglyphs folded to ASCII,
// "rn" read as "m" and "vv" as "w".
func skeleton(domain string) string {
	folded := strings.Map(func(r rune) rune { return confusable(unicode.ToLower(r)) }, domain)
	return strings.ReplaceAll(strings.ReplaceAll(folded, "rn", "m"), "vv", "w")
}

// editDistance is the Damerau-Levenshtein distance (optimal string
// alignment: insertions, deletions, substitutions and swaps of neighbours).
func editDistance(first, second string) int {
	a, b := []rune(first), []rune(second)
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			v := min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				v = min(v, d[i-2][j-2]+1)
			}
			d[i][j] = v
		}
	}
	return d[len(a)][len(b)]
}

// registrableSet gives the registrable domains of domains, in ASCII form,
// sorted and without repetitions.
func registrableSet(domains []string) []string {
	set := make([]string, 0, len(domains))
	for _, d := range domains {
		if reg := address.RegistrableDomain(toASCII(d)); reg != "" {
			set = append(set, reg)
		}
	}
	slices.Sort(set)
	return slices.Compact(set)
}

// mailProviders are never reported as imitating another known domain:
// mail.com and email.com are not typos of gmail.com.
var mailProviders = []string{
	"aol.com", "bol.com.br", "email.com", "fastmail.com", "gmail.com", "gmx.com", "gmx.de", "gmx.net", "googlemail.com",
	"hey.com", "hotmail.com", "icloud.com", "ig.com.br", "live.com", "mac.com", "mail.com", "mail.ru", "me.com",
	"msn.com", "outlook.com", "pm.me", "proton.me", "protonmail.com", "terra.com.br", "tutanota.com", "uol.com.br",
	"web.de", "yahoo.com", "yahoo.com.br", "yandex.com", "yandex.ru", "ymail.com", "zoho.com",
}

// lookalike finds the domain of known (a registrableSet) that domain
// imitates, if any: the same skeleton (IDN homographs, confusable
// characters), or a name one or two edits away from a known one under the
// same suffix (two only for names of 8 characters or more; names shorter
// than 4 are not compared). Not lookalikes: subdomains of known domains, the
// same name under another suffix (acme.co and acme.com), a name that is
// another one with letters added in front (cloud.com and icloud.com), and
// the large mail providers.
func lookalike(domain string, known []string) (string, bool) {
	reg := address.RegistrableDomain(toASCII(domain))
	if reg == "" || isIP(reg) || slices.Contains(known, reg) || slices.Contains(mailProviders, reg) {
		return "", false
	}
	skel := skeleton(toUnicode(reg))
	name, suffix, _ := strings.Cut(skel, ".")
	length := utf8.RuneCountInString(name)
	best, bestDistance := "", 0
	for _, k := range known {
		if isIP(k) {
			continue
		}
		knownSkel := skeleton(toUnicode(k))
		if knownSkel == skel {
			return k, true
		}
		knownName, knownSuffix, _ := strings.Cut(knownSkel, ".")
		knownLength := utf8.RuneCountInString(knownName)
		if knownSuffix != suffix || knownLength < 4 {
			continue
		}
		if len(name) != len(knownName) && (strings.HasSuffix(name, knownName) || strings.HasSuffix(knownName, name)) {
			continue
		}
		limit := 1
		if knownLength >= 8 {
			limit = 2
		}
		if length < knownLength-limit || length > knownLength+limit {
			continue
		}
		if d := editDistance(name, knownName); d >= 1 && d <= limit && (best == "" || d < bestDistance) {
			best, bestDistance = k, d
		}
	}
	return best, best != ""
}

func isIP(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}
