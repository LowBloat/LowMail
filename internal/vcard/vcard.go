// Package vcard reads vCards (versions 2.1, 3.0 and 4.0) and writes them
// (3.0) for the address book, and reads the CSV exports of webmails and
// Outlook.
package vcard

import (
	"bytes"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	encoding "golang.org/x/text/encoding/unicode"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/model"
)

// foldAt is the longest line written, in octets (RFC 6350 section 3.2).
const foldAt = 75

var escapes = strings.NewReplacer(`\`, `\\`, "\n", `\n`, ",", `\,`, ";", `\;`)

func escape(s string) string { return escapes.Replace(s) }

func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			if i++; i == len(s) {
				break
			}
			if c = s[i]; c == 'n' || c == 'N' {
				c = '\n'
			}
		}
		out = append(out, c)
	}
	return string(out)
}

// writer puts a card together from lines without their folding.
type writer struct{ strings.Builder }

func (w *writer) line(line string) {
	room := foldAt
	for len(line) > room {
		cut := room
		for cut > room-utf8.UTFMax && !utf8.RuneStart(line[cut]) {
			cut--
		}
		w.WriteString(line[:cut] + "\r\n ")
		line = line[cut:]
		// The space that marks the continuation counts.
		room = foldAt - 1
	}
	w.WriteString(line + "\r\n")
}

// optional writes a property that is left out when it is empty.
func (w *writer) optional(name, value string) {
	if value != "" {
		w.line(name + ":" + escape(value))
	}
}

// name writes N, with the last word as the family name.
func (w *writer) name(name string) {
	i := strings.LastIndexByte(name, ' ')
	w.line("N:" + escape(name[i+1:]) + ";" + escape(name[:max(i, 0)]) + ";;;")
}

func (w *writer) categories(groups []string) {
	if len(groups) == 0 {
		return
	}
	escaped := make([]string, len(groups))
	for i, g := range groups {
		escaped[i] = escape(g)
	}
	w.line("CATEGORIES:" + strings.Join(escaped, ","))
}

// displayName is the name of a contact, or else its first address.
func displayName(c *model.Contact) string {
	if c.Name == "" && len(c.Emails) > 0 {
		return c.Emails[0]
	}
	return c.Name
}

// Export writes contacts as vCard 3.0.
func Export(contacts []model.Contact) string {
	var out writer
	for i := range contacts {
		c := &contacts[i]
		out.line("BEGIN:VCARD")
		out.line("VERSION:3.0")
		name := displayName(c)
		out.line("FN:" + escape(name))
		out.name(name)
		for i, e := range c.Emails {
			kind := "EMAIL;TYPE=INTERNET"
			if i == 0 {
				kind += ",PREF"
			}
			out.line(kind + ":" + escape(e))
		}
		for _, p := range c.Phones {
			out.line("TEL:" + escape(p))
		}
		out.optional("ORG", c.Organization)
		out.optional("TITLE", c.JobTitle)
		if birthday := model.Str(c.Birthday); birthday != "" {
			out.line("BDAY:" + birthday)
		}
		out.optional("NOTE", c.Notes)
		out.categories(c.Groups)
		out.line("UID:" + c.ID)
		out.line("END:VCARD")
	}
	return out.String()
}

// SyncFields has the fields CardDAV sync compares in one string: two
// versions of a contact are the same card when these are equal. The store
// keeps it, so the same fields must always give the same bytes.
func SyncFields(c *model.Contact) string {
	emails := make([]string, len(c.Emails))
	for i, e := range c.Emails {
		emails[i] = lower(strings.TrimSpace(e))
	}
	phones := make([]string, len(c.Phones))
	for i, p := range c.Phones {
		phones[i] = strings.TrimSpace(p)
	}
	fields, _ := json.Marshal([]any{
		strings.TrimSpace(c.Name),
		emails,
		phones,
		strings.TrimSpace(c.Organization),
		strings.TrimSpace(c.JobTitle),
		strings.TrimRightFunc(c.Notes, unicode.IsSpace),
		strings.TrimSpace(model.Str(c.Birthday)),
		c.Groups,
	}, jsontext.AllowInvalidUTF8(true))
	return string(fields)
}

// lower lower-cases s with the full Unicode rules.
func lower(s string) string { return cases.Lower(language.Und).String(s) }

// upper has the ASCII letters of s in upper case, how names are compared.
func upper(s string) string {
	return strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		return c
	}, s)
}

// WriteCard is the card to write for c: the server's card raw with the
// contact's fields put in (lines whose value did not change stay as the
// server wrote them, with their parameters; properties LowMail does not
// show, like photos and addresses, stay too), or a new vCard 3.0 with uid
// when raw is "".
func WriteCard(raw, uid string, c *model.Contact) string {
	lines := unfold(raw)
	is := func(want string) func(string) bool {
		return func(line string) bool { return upper(strings.TrimSpace(line)) == want }
	}
	begin, end := slices.IndexFunc(lines, is("BEGIN:VCARD")), slices.IndexFunc(lines, is("END:VCARD"))
	if begin >= 0 && end > begin {
		lines = lines[begin+1 : end]
	} else {
		lines = nil
	}
	var old model.Contact
	if cards := Import(raw); len(cards) > 0 {
		old = cards[0]
	}
	name := displayName(c)

	// The addresses and numbers of the contact, true for those that a line
	// kept already has.
	emails, phones := map[string]bool{}, map[string]bool{}
	for _, e := range c.Emails {
		emails[upper(strings.TrimSpace(e))] = false
	}
	for _, p := range c.Phones {
		phones[strings.TrimSpace(p)] = false
	}
	take := func(values map[string]bool, value string) bool {
		taken, wanted := values[value]
		if wanted {
			values[value] = true
		}
		return wanted && !taken
	}

	var kept []string
	has := map[string]bool{}
	for _, line := range lines {
		property, value, ok := parseLine(line)
		if !ok {
			continue
		}
		keep := true
		switch property {
		case "FN", "N":
			keep = old.Name != "" && old.Name == name
		case "EMAIL":
			keep = take(emails, upper(strings.TrimSpace(unescape(strings.TrimSpace(value)))))
		case "TEL":
			keep = take(phones, strings.TrimSpace(unescape(phoneOf(value))))
		case "ORG":
			keep = old.Organization == c.Organization
		case "TITLE":
			keep = old.JobTitle == c.JobTitle
		case "BDAY":
			keep = (old.Birthday == nil) == (c.Birthday == nil) && model.Str(old.Birthday) == model.Str(c.Birthday)
		case "NOTE":
			keep = old.Notes == c.Notes
		case "CATEGORIES":
			keep = slices.Equal(old.Groups, c.Groups)
		case "REV", "BEGIN", "END":
			// The server sets its own revision.
			keep = false
		}
		if keep {
			kept = append(kept, line)
			has[property] = true
		}
	}

	var out writer
	out.line("BEGIN:VCARD")
	if !has["VERSION"] {
		out.line("VERSION:3.0")
	}
	for _, line := range kept {
		out.line(line)
	}
	if !has["UID"] {
		out.line("UID:" + escape(uid))
	}
	if !has["FN"] {
		out.line("FN:" + escape(name))
	}
	if !has["N"] {
		out.name(name)
	}
	email, phone := "EMAIL;TYPE=INTERNET:", "TEL:"
	if slices.ContainsFunc(lines, is("VERSION:4.0")) {
		email, phone = "EMAIL:", "TEL;VALUE=text:"
	}
	for _, e := range c.Emails {
		if e = strings.TrimSpace(e); e != "" && !emails[upper(e)] {
			out.line(email + escape(e))
		}
	}
	for _, p := range c.Phones {
		if p = strings.TrimSpace(p); p != "" && !phones[p] {
			out.line(phone + escape(p))
		}
	}
	if !has["ORG"] {
		out.optional("ORG", c.Organization)
	}
	if !has["TITLE"] {
		out.optional("TITLE", c.JobTitle)
	}
	if birthday := strings.TrimSpace(model.Str(c.Birthday)); !has["BDAY"] && birthday != "" && !strings.ContainsAny(birthday, "\r\n") {
		out.line("BDAY:" + birthday)
	}
	if !has["NOTE"] {
		out.optional("NOTE", c.Notes)
	}
	if !has["CATEGORIES"] {
		out.categories(c.Groups)
	}
	out.line("END:VCARD")
	return out.String()
}

// splitUnescaped splits a value at the separators that have no backslash
// before them, and undoes the escapes.
func splitUnescaped(s string, sep byte) []string {
	var parts []string
	begin := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case sep:
			parts = append(parts, unescape(s[begin:i]))
			begin = i + 1
		}
	}
	return append(parts, unescape(s[begin:]))
}

func decodeQuotedPrintable(value string) string {
	out := make([]byte, 0, len(value))
	for i := 0; i < len(value); i++ {
		if value[i] == '=' && i+2 < len(value) {
			if b, err := hex.DecodeString(value[i+1 : i+3]); err == nil {
				out = append(out, b...)
				i += 2
				continue
			}
		}
		out = append(out, value[i])
	}
	text, _ := encoding.UTF8.NewDecoder().Bytes(out)
	return string(text)
}

const quotedPrintable = "QUOTED-PRINTABLE"

// unfold makes content lines of a text: a line that starts with a space or
// tab goes on with the one before, and so does the one after a soft line
// break (=) of the quoted-printable of vCard 2.1.
func unfold(text string) []string {
	var lines []string
	// The last line, which may have very many pieces.
	var last []byte
	encoded := false
	softBreak := func() bool {
		if !bytes.HasSuffix(last, []byte("=")) {
			return false
		}
		encoded = encoded || strings.Contains(upper(string(last)), quotedPrintable)
		return encoded
	}
	text = strings.ReplaceAll(strings.TrimPrefix(text, "\uFEFF"), "\r\n", "\n")
	for i, line := range strings.Split(text, "\n") {
		switch {
		case i > 0 && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			last = append(last, line[1:]...)
		case i > 0 && softBreak():
			last = append(last[:len(last)-1], line...)
		default:
			if i > 0 {
				lines = append(lines, string(last))
			}
			last = append(last[:0], line...)
			encoded = false
		}
	}
	return append(lines, string(last))
}

// parseLine takes the name of a property (in upper case, without its group:
// item1.EMAIL) and its value (still escaped) out of a content line.
func parseLine(line string) (name, value string, ok bool) {
	head, value, ok := strings.Cut(line, ":")
	if !ok {
		return "", "", false
	}
	name, params, _ := strings.Cut(upper(head), ";")
	if strings.Contains(params, quotedPrintable) {
		value = decodeQuotedPrintable(value)
	}
	return name[strings.LastIndexByte(name, '.')+1:], value, true
}

// phoneOf is the value of a TEL, which vCard 4.0 writes as an address, still
// escaped.
func phoneOf(value string) string {
	value = strings.TrimSpace(value)
	for strings.HasPrefix(value, "tel:") {
		value = value[len("tel:"):]
	}
	return value
}

// Import reads the contacts of a text with vCards.
func Import(text string) []model.Contact {
	var contacts []model.Contact
	var c *model.Contact
	for _, line := range unfold(text) {
		name, value, ok := parseLine(line)
		if !ok {
			continue
		}
		if name == "BEGIN" && upper(value) == "VCARD" {
			c = &model.Contact{}
			continue
		}
		if c == nil {
			continue
		}
		trimmed := strings.TrimSpace(value)
		switch name {
		case "END":
			if upper(value) != "VCARD" {
				continue
			}
			c.Name = displayName(c)
			if c.Name != "" || len(c.Emails) > 0 {
				contacts = append(contacts, *c)
			}
			c = nil
		case "FN":
			c.Name = unescape(trimmed)
		case "N":
			if c.Name == "" {
				parts := append(splitUnescaped(value, ';'), "")
				c.Name = strings.TrimSpace(parts[1] + " " + parts[0])
			}
		case "EMAIL":
			if email := unescape(trimmed); email != "" {
				c.Emails = append(c.Emails, email)
			}
		case "TEL":
			c.Phones = append(c.Phones, unescape(phoneOf(value)))
		case "ORG":
			units := slices.DeleteFunc(splitUnescaped(value, ';'), func(s string) bool { return s == "" })
			c.Organization = strings.Join(units, ", ")
		case "TITLE":
			c.JobTitle = unescape(trimmed)
		case "NOTE":
			c.Notes = unescape(value)
		case "BDAY":
			c.Birthday = &trimmed
		case "CATEGORIES":
			c.Groups = nil
			for _, group := range splitUnescaped(value, ',') {
				if group = strings.TrimSpace(group); group != "" {
					c.Groups = append(c.Groups, group)
				}
			}
		}
	}
	return contacts
}
