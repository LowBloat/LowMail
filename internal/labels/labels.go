// Package labels makes IMAP keywords with a display name and a colour.
//
// The keyword (an IMAP atom such as $label_work) is made from the name once,
// when the label is created, and never changes: renaming or recolouring a
// label only touches its definition in the store, never the messages.
// Definitions live next to the settings (kv key "labels").
package labels

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
	"uuid"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// Prefix of the keywords LowMail makes for labels.
	Prefix = "$label_"
	// MaxName is the longest label name, in characters.
	MaxName = 60
	// MaxLabels per account.
	MaxLabels = 100
	// maxKeyword is the longest keyword (other clients and servers cope with
	// far more, but a short one keeps STORE and SEARCH lines small).
	maxKeyword = 48
)

// ValidKeyword reports whether k can be sent as a keyword in STORE and
// SEARCH: an IMAP atom (RFC 3501 flag-keyword), never a system flag.
func ValidKeyword(k string) bool {
	if k == "" || len(k) > 128 {
		return false
	}
	for i := range len(k) {
		if b := k[i]; b <= ' ' || b >= 0x7f || strings.IndexByte(`(){%*"\]`, b) >= 0 {
			return false
		}
	}
	return true
}

var accents = map[rune]rune{
	'á': 'a', 'à': 'a', 'â': 'a', 'ã': 'a', 'ä': 'a', 'å': 'a',
	'é': 'e', 'è': 'e', 'ê': 'e', 'ë': 'e',
	'í': 'i', 'ì': 'i', 'î': 'i', 'ï': 'i',
	'ó': 'o', 'ò': 'o', 'ô': 'o', 'õ': 'o', 'ö': 'o',
	'ú': 'u', 'ù': 'u', 'û': 'u', 'ü': 'u',
	'ç': 'c', 'ñ': 'n',
}

// slug is name in lower-case ASCII without accents, other characters as _.
func slug(name string) string {
	out := make([]byte, 0, len(name))
	for _, c := range lower(name) {
		if plain, ok := accents[c]; ok {
			c = plain
		}
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			out = append(out, byte(c))
		case len(out) > 0 && out[len(out)-1] != '_':
			out = append(out, '_')
		}
	}
	out = out[:min(len(out), maxKeyword-len(Prefix)-4)]
	return strings.TrimRight(string(out), "_")
}

// KeywordFor is a keyword for a new label called name, unlike the ones taken
// (compared without case, as IMAP does).
func KeywordFor(name string, taken []string) string {
	base := Prefix + slug(name)
	if base == Prefix {
		base += uuid.NewV4().String()[:8]
	}
	keyword := base
	for n := 2; slices.ContainsFunc(taken, func(t string) bool { return asciiLower(t) == keyword }); n++ {
		keyword = fmt.Sprintf("%s_%d", base, n)
	}
	return keyword
}

// asciiLower lower-cases A to Z only.
func asciiLower(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		return c
	}, s)
}

// lower lower-cases s with the full Unicode rules.
func lower(s string) string { return cases.Lower(language.Und).String(s) }

// Prepare checks a label from the interface and gives it an id and a keyword
// when it is new. existing are the account's labels.
func Prepare(label model.Label, existing []model.Label) (model.Label, error) {
	fail := func(message string) (model.Label, error) { return model.Label{}, apperr.NewInvalid(message) }
	label.Name = strings.TrimSpace(label.Name)
	if label.Name == "" {
		return fail("Give the label a name.")
	}
	if utf8.RuneCountInString(label.Name) > MaxName {
		return fail("The name is too long.")
	}
	if label.Color == "" {
		label.Color = model.LabelColors[0]
	}
	if !slices.Contains(model.LabelColors[:], label.Color) {
		return fail("Unknown colour.")
	}
	name := lower(label.Name)
	taken := make([]string, len(existing))
	old := -1
	for i, l := range existing {
		if l.ID == label.ID && l.ID != "" {
			old = i
		} else if lower(l.Name) == name {
			return fail("A label with this name already exists.")
		}
		taken[i] = l.Keyword
	}
	if old >= 0 {
		// The keyword stays what it was: renaming never touches messages.
		label.Keyword = existing[old].Keyword
		return label, nil
	}
	if len(existing) >= MaxLabels {
		return fail(fmt.Sprintf("Keep at most %d labels.", MaxLabels))
	}
	label.ID = uuid.NewV4().String()
	label.Keyword = KeywordFor(label.Name, taken)
	return label, nil
}
