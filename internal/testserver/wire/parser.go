package wire

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// ParseError says what is wrong with a command, in the words of the BAD (or,
// in ManageSieve, NO) response.
type ParseError string

func (e ParseError) Error() string { return string(e) }

// IsAtomChar says whether an atom can have c: no controls, spaces, 8-bit
// bytes or atom-specials ("]" is out too).
func IsAtomChar(c byte) bool {
	return c > 0x20 && c < 0x7f && strings.IndexByte(`(){%*"\]`, c) < 0
}

// isAStringChar is for unquoted strings, which can have a "]".
func isAStringChar(c byte) bool { return IsAtomChar(c) || c == ']' }

// Star is the "*" of a sequence set: the highest number there is. No message
// has the number 0.
const Star uint32 = 0

// SeqRange are the numbers from one to the other, both included, in either
// order.
type SeqRange struct{ From, To uint32 }

// SeqSet is a sequence set such as "1:4,7,9:*".
type SeqSet []SeqRange

// Contains says whether n is in the set, with highest in place of "*".
// Because ranges have no order, "100:*" has the highest number even when that
// is below 100.
func (s SeqSet) Contains(n, highest uint32) bool {
	for _, r := range s {
		if r.From == Star {
			r.From = highest
		}
		if r.To == Star {
			r.To = highest
		}
		if n >= min(r.From, r.To) && n <= max(r.From, r.To) {
			return true
		}
	}
	return false
}

// Parser takes a command apart from left to right (RFC 3501 section 9). The
// command is complete: its literals are in place, "{n}" and a line break
// followed by the data, and its last line end is gone.
//
// Every method that returns an error returns a ParseError.
type Parser struct {
	buf []byte
	pos int
}

// NewParser starts at the beginning of the command.
func NewParser(command []byte) *Parser { return &Parser{buf: command} }

// Peek is the next byte, 0 at the end of the command.
func (p *Parser) Peek() byte { return p.PeekAt(0) }

// PeekAt is the byte n places after the next one, 0 when there is none.
func (p *Parser) PeekAt(n int) byte {
	if p.pos+n >= len(p.buf) {
		return 0
	}
	return p.buf[p.pos+n]
}

// AtEnd says whether everything has been read.
func (p *Parser) AtEnd() bool { return p.pos >= len(p.buf) }

// Eat takes c if it is next.
func (p *Parser) Eat(c byte) bool {
	if p.AtEnd() || p.buf[p.pos] != c {
		return false
	}
	p.pos++
	return true
}

// Expect takes c, which has to be next.
func (p *Parser) Expect(c byte) error {
	if !p.Eat(c) {
		return ParseError(fmt.Sprintf("expected '%c'", c))
	}
	return nil
}

// Space takes one or more spaces.
func (p *Parser) Space() error {
	if !p.SkipSpace() {
		return ParseError("expected space")
	}
	return nil
}

// SkipSpace takes the spaces that are there and says whether there were any.
func (p *Parser) SkipSpace() bool {
	start := p.pos
	for p.Eat(' ') {
	}
	return p.pos > start
}

// End is the error for anything but spaces up to the end of the command.
func (p *Parser) End() error {
	p.SkipSpace()
	if !p.AtEnd() {
		return ParseError("unexpected extra arguments")
	}
	return nil
}

// TakeWhile takes the bytes up to the first one that is not wanted. They
// share memory with the command.
func (p *Parser) TakeWhile(wanted func(c byte) bool) []byte {
	start := p.pos
	for !p.AtEnd() && wanted(p.buf[p.pos]) {
		p.pos++
	}
	return p.buf[start:p.pos]
}

// Atom reads a name, a command for example.
func (p *Parser) Atom() (string, error) {
	a := p.TakeWhile(IsAtomChar)
	if len(a) == 0 {
		return "", ParseError("expected atom")
	}
	return string(a), nil
}

// Tag reads the tag of a command.
func (p *Parser) Tag() (string, error) {
	t := p.TakeWhile(func(c byte) bool { return isAStringChar(c) && c != '+' })
	if len(t) == 0 {
		return "", ParseError("missing tag")
	}
	return string(t), nil
}

// Keyword takes the next atom if it is the word, in any letter case.
func (p *Parser) Keyword(word string) bool {
	start := p.pos
	if EqualFold(string(p.TakeWhile(IsAtomChar)), word) {
		return true
	}
	p.pos = start
	return false
}

func (p *Parser) quoted() ([]byte, error) {
	if err := p.Expect('"'); err != nil {
		return nil, err
	}
	out := []byte{}
	for !p.AtEnd() {
		c := p.buf[p.pos]
		if c == '\r' || c == '\n' {
			break
		}
		p.pos++
		if c == '"' {
			return out, nil
		}
		if c == '\\' {
			if p.AtEnd() {
				break
			}
			c = p.buf[p.pos]
			p.pos++
		}
		out = append(out, c)
	}
	return nil, ParseError("unterminated quoted string")
}

// Literal reads "{n}" or "{n+}", a line break and n bytes.
func (p *Parser) Literal() ([]byte, error) {
	if err := p.Expect('{'); err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(string(p.TakeWhile(isDigit)), 10, 64)
	if err != nil {
		return nil, ParseError("invalid literal length")
	}
	p.Eat('+')
	if err := p.Expect('}'); err != nil {
		return nil, err
	}
	p.Eat('\r')
	if err := p.Expect('\n'); err != nil {
		return nil, err
	}
	if n > uint64(len(p.buf)-p.pos) {
		return nil, ParseError("truncated literal")
	}
	start := p.pos
	p.pos += int(n)
	return append([]byte{}, p.buf[start:p.pos]...), nil
}

// QuotedOrLiteral reads a string in quotes or as a literal, the only two ways
// ManageSieve has. The bytes are the caller's.
func (p *Parser) QuotedOrLiteral() ([]byte, error) {
	switch p.Peek() {
	case '"':
		return p.quoted()
	case '{':
		return p.Literal()
	}
	return nil, ParseError("expected string")
}

// AString reads a string that may also come without quotes, 8-bit bytes
// included. The bytes are the caller's.
func (p *Parser) AString() ([]byte, error) {
	return p.unquotedOr(isAStringChar, "expected astring")
}

// AStringText is AString as text.
func (p *Parser) AStringText() (string, error) {
	s, err := p.AString()
	return Text(s), err
}

// ListMailbox reads a mailbox pattern: an AString that can have "%" and "*"
// without quotes.
func (p *Parser) ListMailbox() (string, error) {
	s, err := p.unquotedOr(func(c byte) bool { return isAStringChar(c) || c == '%' || c == '*' }, "expected mailbox pattern")
	return Text(s), err
}

func (p *Parser) unquotedOr(allowed func(c byte) bool, missing ParseError) ([]byte, error) {
	if c := p.Peek(); c == '"' || c == '{' {
		return p.QuotedOrLiteral()
	}
	s := p.TakeWhile(func(c byte) bool { return allowed(c) || c >= 0x80 })
	if len(s) == 0 {
		return nil, missing
	}
	return bytes.Clone(s), nil
}

// Number reads a number of 32 bits.
func (p *Parser) Number() (uint32, error) {
	n, err := p.number(32)
	return uint32(n), err
}

// Number64 reads a number of 64 bits, such as a mod-sequence.
func (p *Parser) Number64() (uint64, error) { return p.number(64) }

func (p *Parser) number(bits int) (uint64, error) {
	n, err := strconv.ParseUint(string(p.TakeWhile(isDigit)), 10, bits)
	if err != nil {
		return 0, ParseError("expected number")
	}
	return n, nil
}

func (p *Parser) sequenceNumber() (uint32, error) {
	if p.Eat('*') {
		return Star, nil
	}
	n, err := p.Number()
	if err == nil && n == 0 {
		err = ParseError("sequence numbers start at 1")
	}
	return n, err
}

// SequenceSet reads message numbers or UIDs.
func (p *Parser) SequenceSet() (SeqSet, error) {
	var set SeqSet
	for {
		from, err := p.sequenceNumber()
		if err != nil {
			return nil, err
		}
		to := from
		if p.Eat(':') {
			if to, err = p.sequenceNumber(); err != nil {
				return nil, err
			}
		}
		set = append(set, SeqRange{from, to})
		if !p.Eat(',') {
			return set, nil
		}
	}
}

// Flag reads a flag (\Seen), a keyword or \*.
func (p *Parser) Flag() (string, error) {
	prefix := ""
	if p.Eat('\\') {
		if p.Eat('*') {
			return `\*`, nil
		}
		prefix = `\`
	}
	name, err := p.Atom()
	if err != nil {
		return "", err
	}
	return prefix + name, nil
}

// FlagList reads flags in parentheses.
func (p *Parser) FlagList() ([]string, error) {
	return p.list(p.Flag, "unterminated flag list")
}

// AtomList reads atoms in parentheses and makes them upper case.
func (p *Parser) AtomList() ([]string, error) {
	return p.list(func() (string, error) {
		a, err := p.Atom()
		return Upper(a), err
	}, "unterminated list")
}

func (p *Parser) list(item func() (string, error), unterminated ParseError) ([]string, error) {
	if err := p.Expect('('); err != nil {
		return nil, err
	}
	var items []string
	p.SkipSpace()
	for !p.Eat(')') {
		s, err := item()
		if err != nil {
			return nil, err
		}
		items = append(items, s)
		p.SkipSpace()
		if p.AtEnd() {
			return nil, unterminated
		}
	}
	return items, nil
}

// Date reads the day of a search, with or without quotes.
func (p *Parser) Date() (Date, error) {
	var text []byte
	if p.Peek() == '"' {
		var err error
		if text, err = p.quoted(); err != nil {
			return Date{}, err
		}
	} else {
		text = p.TakeWhile(func(c byte) bool {
			return isDigit(c) || lower(c) >= 'a' && lower(c) <= 'z' || c == '-'
		})
	}
	date, ok := ParseDate(string(text))
	if !ok {
		return Date{}, ParseError("invalid date")
	}
	return date, nil
}

// DateTime reads the date-time of APPEND, which has quotes.
func (p *Parser) DateTime() (time.Time, error) {
	text, err := p.quoted()
	if err != nil {
		return time.Time{}, err
	}
	t, ok := ParseDateTime(string(text))
	if !ok {
		return time.Time{}, ParseError("invalid date-time")
	}
	return t, nil
}
