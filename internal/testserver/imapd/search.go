package imapd

import (
	"strings"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// candidate is a message that a search looks at.
type candidate struct {
	seq uint32
	// Message is Recent if it is for the session.
	mailstore.Message
}

// number is the UID or the sequence number.
func (c *candidate) number(uid bool) uint32 {
	if uid {
		return c.UID
	}
	return c.seq
}

// sentUnix is the time of the Date field, or else of the arrival.
func (c *candidate) sentUnix() int64 {
	if sent := c.Data.Meta().Sent; sent != nil {
		return sent.Unix
	}
	return c.InternalDate.Unix()
}

func (c *candidate) sentDay() wire.Date {
	if sent := c.Data.Meta().Sent; sent != nil {
		return sent.Day
	}
	return wire.DateOf(c.InternalDate)
}

// highest are the numbers that "*" stands for.
type highest struct{ seq, uid uint32 }

// filter is a search key (RFC 3501 section 6.4.4): it says whether the
// message is a match.
type filter func(c *candidate, last highest) bool

func not(f filter) filter {
	return func(c *candidate, last highest) bool { return !f(c, last) }
}

func or(a, b filter) filter {
	return func(c *candidate, last highest) bool { return a(c, last) || b(c, last) }
}

func and(filters []filter) filter {
	return func(c *candidate, last highest) bool {
		for _, f := range filters {
			if !f(c, last) {
				return false
			}
		}
		return true
	}
}

// charsetArg reads the charset of a search. Commands are in UTF-8 anyway, so
// that is the only one there is.
func charsetArg(p *wire.Parser) error {
	name, err := textArg(p)
	if err != nil {
		return err
	}
	if !wire.EqualFold(name, "UTF-8") && !wire.EqualFold(name, "US-ASCII") {
		return refusal("[BADCHARSET (UTF-8 US-ASCII)] Unsupported charset")
	}
	return nil
}

// parseSearch reads search keys up to the end of the command. A message has to
// match all of them.
func parseSearch(p *wire.Parser) (filter, error) {
	var filters []filter
	for {
		f, err := parseKey(p, 0)
		if err != nil {
			return nil, err
		}
		filters = append(filters, f)
		p.SkipSpace()
		if p.AtEnd() {
			return and(filters), nil
		}
	}
}

// maxDepth is how deep NOT, OR and parentheses can nest.
const maxDepth = 64

func parseKey(p *wire.Parser, depth int) (filter, error) {
	if depth > maxDepth {
		return nil, bad("search program nested too deeply")
	}
	if p.Eat('(') {
		return parseGroup(p, depth+1)
	}
	if c := p.Peek(); isDigit(c) || c == '*' {
		set, err := p.SequenceSet()
		return func(c *candidate, last highest) bool { return set.Contains(c.seq, last.seq) }, err
	}
	word, err := p.Atom()
	if err != nil {
		return nil, err
	}
	word = wire.Upper(word)
	switch name, absent := strings.CutPrefix(word, "UN"); name {
	case "SEEN", "FLAGGED", "ANSWERED", "DELETED", "DRAFT":
		return hasFlag(`\`+name, !absent), nil
	case "KEYWORD":
		if err := p.Space(); err != nil {
			return nil, err
		}
		flag, err := p.Flag()
		return hasFlag(flag, !absent), err
	}
	switch word {
	case "ALL":
		return and(nil), nil
	case "RECENT":
		return isRecent, nil
	case "OLD":
		return not(isRecent), nil
	case "NEW":
		return and([]filter{isRecent, hasFlag(`\Seen`, false)}), nil
	case "FROM":
		return contains(p, func(m *mailstore.Meta) string { return m.From })
	case "TO":
		return contains(p, func(m *mailstore.Meta) string { return m.To })
	case "CC":
		return contains(p, func(m *mailstore.Meta) string { return m.Cc })
	case "BCC":
		return contains(p, func(m *mailstore.Meta) string { return m.Bcc })
	case "SUBJECT":
		return contains(p, func(m *mailstore.Meta) string { return m.Subject })
	case "BODY":
		text, err := needleArg(p)
		return func(c *candidate, _ highest) bool { return strings.Contains(c.Data.BodyText(), text) }, err
	case "TEXT":
		text, err := needleArg(p)
		return func(c *candidate, _ highest) bool {
			return headerContains(c.Data, text) || strings.Contains(c.Data.BodyText(), text)
		}, err
	case "HEADER":
		name, err := textArg(p)
		if err != nil {
			return nil, err
		}
		text, err := needleArg(p)
		return func(c *candidate, _ highest) bool { return fieldContains(c.Data, name, text) }, err
	case "BEFORE", "ON", "SINCE":
		return parseDateKey(p, word, func(c *candidate) wire.Date { return wire.DateOf(c.InternalDate) })
	case "SENTBEFORE", "SENTON", "SENTSINCE":
		return parseDateKey(p, strings.TrimPrefix(word, "SENT"), (*candidate).sentDay)
	case "LARGER", "SMALLER":
		if err := p.Space(); err != nil {
			return nil, err
		}
		n, err := p.Number64()
		if word == "LARGER" {
			return func(c *candidate, _ highest) bool { return uint64(c.Size()) > n }, err
		}
		return func(c *candidate, _ highest) bool { return uint64(c.Size()) < n }, err
	case "UID":
		set, err := setArg(p)
		return func(c *candidate, last highest) bool { return set.Contains(c.UID, last.uid) }, err
	case "NOT":
		f, err := parseOperand(p, depth+1)
		return not(f), err
	case "OR":
		a, err := parseOperand(p, depth+1)
		if err != nil {
			return nil, err
		}
		b, err := parseOperand(p, depth+1)
		return or(a, b), err
	}
	return nil, bad("unknown search key %s", word)
}

// parseGroup reads the keys up to the closing parenthesis.
func parseGroup(p *wire.Parser, depth int) (filter, error) {
	var filters []filter
	p.SkipSpace()
	for !p.Eat(')') {
		f, err := parseKey(p, depth)
		if err != nil {
			return nil, err
		}
		filters = append(filters, f)
		p.SkipSpace()
		if p.AtEnd() {
			return nil, bad("unterminated search group")
		}
	}
	return and(filters), nil
}

func parseOperand(p *wire.Parser, depth int) (filter, error) {
	if err := p.Space(); err != nil {
		return nil, err
	}
	return parseKey(p, depth)
}

func isRecent(c *candidate, _ highest) bool { return c.Recent }

func hasFlag(flag string, want bool) filter {
	return func(c *candidate, _ highest) bool { return c.HasFlag(flag) == want }
}

func parseDateKey(p *wire.Parser, cmp string, of func(*candidate) wire.Date) (filter, error) {
	if err := p.Space(); err != nil {
		return nil, err
	}
	day, err := p.Date()
	return func(c *candidate, _ highest) bool {
		switch n := of(c).Compare(day); cmp {
		case "BEFORE":
			return n < 0
		case "ON":
			return n == 0
		default:
			return n >= 0
		}
	}, err
}

// needleArg reads a text to search for and makes it lower case, as all texts
// that are searched.
func needleArg(p *wire.Parser) (string, error) {
	text, err := textArg(p)
	return mailstore.Lower(text), err
}

// contains reads the text to search for in a decoded value of the header.
func contains(p *wire.Parser, value func(*mailstore.Meta) string) (filter, error) {
	text, err := needleArg(p)
	return func(c *candidate, _ highest) bool {
		return strings.Contains(mailstore.Lower(value(c.Data.Meta())), text)
	}, err
}

// fieldContains is for HEADER: with an empty text the field only has to be
// there.
func fieldContains(data *mailstore.MessageData, name, text string) bool {
	for _, field := range mailstore.HeaderFields(data.Header()) {
		if field.Is(name) && strings.Contains(mailstore.Lower(mailstore.DecodeText(field.Value)), text) {
			return true
		}
	}
	return false
}

// headerContains is the half of TEXT that looks at the header, names of the
// fields included.
func headerContains(data *mailstore.MessageData, text string) bool {
	for _, field := range mailstore.HeaderFields(data.Header()) {
		if strings.Contains(mailstore.Lower(mailstore.DecodeText(field.Value)), text) || strings.Contains(mailstore.Lower(field.Name), text) {
			return true
		}
	}
	return false
}
