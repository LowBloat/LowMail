package mailparse

import (
	"strings"
	"unicode"
)

// Address is a mailbox, or a group with its members.
type Address struct {
	// Name is the decoded display name of the mailbox or the name of the
	// group, "" when there is none. A comment after an address without a
	// name ("ana@example.com (Ana)") is its name.
	Name string
	// Address is "" for a mailbox that has only a name, and for a group.
	Address string
	// Group is set for a group ("Friends: a@example.com, b@example.com;"),
	// which has the Members.
	Group   bool
	Members []Address
}

// AddressList has the addresses of a header field in the order they are
// written.
type AddressList []Address

// Mailboxes are the addresses with the members in place of their groups.
func (l AddressList) Mailboxes() []Address {
	var out []Address
	for _, a := range l {
		if a.Group {
			out = append(out, a.Members...)
		} else {
			out = append(out, a)
		}
	}
	return out
}

type addressState uint8

const (
	inName addressState = 1 << iota
	inAngle
	inQuote
	inComment
)

// addressStops has the bytes that mean something in each state; all others
// belong to the text around them.
var addressStops = func() (t [256]addressState) {
	const everywhere = inName | inAngle | inQuote | inComment
	for c, states := range map[byte]addressState{
		'\n': everywhere, '\r': everywhere, ' ': everywhere, '\t': everywhere, '=': everywhere, '\\': everywhere,
		'"': inName | inQuote,
		'(': inName | inAngle | inComment,
		')': inComment,
		'>': inAngle,
		',': inName, '<': inName, '@': inName, ':': inName, ';': inName,
	} {
		t[c] = states
	}
	return t
}()

// phrase is a text put together from the pieces between the quotes, encoded
// words and comments of an address.
type phrase struct {
	text   strings.Builder
	pieces int
}

func (p *phrase) add(piece string, spaced bool) {
	if spaced && p.pieces > 0 {
		p.text.WriteByte(' ')
	}
	p.text.WriteString(leftToRight(piece))
	p.pieces++
}

// leftToRight takes out the characters that make a browser show the text
// after them backwards. With one, moc.knab@evil.example reads
// elpmaxe.live@bank.com, and invoice_fdp.exe reads invoice_exe.pdf. Arabic and
// Hebrew are shown right without them.
func leftToRight(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= '\u202a' && r <= '\u202e' || r >= '\u2066' && r <= '\u2069' {
			return -1
		}
		return r
	}, s)
}

type addressParser struct {
	value []byte
	state addressState
	// around is the state to go back to after a comment of this depth.
	around addressState
	depth  int
	// start and end are of the text that is being read, start < 0 when
	// there is none.
	start, end int
	// email is set by an "@" in that text.
	email bool
	// atStart is set where an encoded word may start.
	atStart bool
	// escaped is set after a backslash. glued means that the next piece
	// goes on right where the one before the backslash ended.
	escaped, glued bool

	name, mail, comment phrase

	// word has the bytes of the encoded words read last. Adjacent ones with
	// the same charset are joined before they are converted, because some
	// programs split a character between two words.
	word        []byte
	wordCharset string
	wordIn      *phrase
	wordSpaced  bool
	// afterWord is set when nothing came after an encoded word: the space
	// between two of them is not part of the text.
	afterWord bool

	list AddressList
	// group is the group that is open, bareName its name without a comment.
	group    *Address
	bareName string
}

// ParseAddresses reads a list of addresses, as in From or To. What cannot be
// an address stays as a mailbox with only a name.
func ParseAddresses(value []byte) AddressList {
	p := addressParser{value: value[:fieldEnd(value, 0)], state: inName, start: -1, atStart: true, afterWord: true}
	p.run()
	p.endText()
	p.endAddress()
	p.endGroup()
	return p.list
}

func (p *addressParser) run() {
	value := p.value
	for i := 0; i < len(value); {
		stop := i
		for stop < len(value) && addressStops[value[stop]]&p.state == 0 {
			stop++
		}
		if stop > i {
			p.extend(i, stop)
			i = stop
			continue
		}
		c := value[i]
		i++
		switch {
		case c == '\n':
			p.endText()
			if i == len(value) || !isBlank(value[i]) {
				return
			}
			if p.state != inQuote {
				p.atStart = true
				i++
			}
		case isBlank(c):
			for i < len(value) && isBlank(value[i]) {
				i++
			}
			p.atStart = true
			p.glued = p.glued && !p.escaped
			p.escaped = false
			if p.state == inQuote {
				if p.start < 0 {
					p.start = stop
				}
				p.end = i
			}
		case c == '\r':
		case c == '\\' && !p.escaped:
			glued := !p.atStart
			if p.start >= 0 {
				if p.state == inQuote {
					p.end = stop
				}
				p.endText()
			}
			p.escaped, p.glued = true, glued
		case c == '=' && p.atStart && !p.escaped && i < len(value) && value[i] == '?':
			if n, ok := p.encodedWord(value[stop:]); ok {
				i = stop + n
			} else {
				p.extend(stop, i)
			}
		case c == ',':
			p.endText()
			p.endAddress()
		case c == '<':
			// What was before it is a name, even with an "@".
			p.email = false
			p.endText()
			p.state = inAngle
		case c == '>':
			p.endText()
			p.state = inName
		case c == '"' && !p.escaped:
			if p.state == inName {
				p.state = inQuote
				p.endText()
			} else {
				p.endText()
				p.state = inName
			}
		case c == '@':
			p.email = true
			p.extend(stop, i)
		case c == '(' && !p.escaped && p.state != inComment:
			p.endText()
			p.around, p.state = p.state, inComment
			p.depth = 1
			p.afterWord = false
		case c == '(' && !p.escaped:
			p.depth++
			p.extend(stop, i)
		case c == ')' && !p.escaped && p.depth > 1:
			p.depth--
			p.extend(stop, i)
		case c == ')' && !p.escaped:
			p.endText()
			p.depth = 0
			p.state = p.around
			p.afterWord = false
		case c == ':' && !p.escaped:
			p.endGroup()
			p.endText()
			p.startGroup()
		case c == ';':
			p.endText()
			p.endAddress()
			p.endGroup()
		default:
			p.extend(stop, i)
		}
	}
}

func (p *addressParser) extend(from, to int) {
	p.escaped, p.atStart = false, false
	if p.start < 0 {
		p.start = from
	}
	p.end = to
}

// endText puts the text that was being read where it belongs.
func (p *addressParser) endText() {
	if p.start < 0 {
		return
	}
	text := lossy(p.value[p.start:p.end])
	p.start = -1
	p.endWord()
	switch {
	case p.state == inQuote:
		p.name.add(text, false)
	case p.state == inComment:
		p.comment.add(text, !p.glued)
		p.glued = false
	case p.state == inName && !p.email:
		p.name.add(text, !p.glued)
		p.glued = false
	default:
		p.mail.add(text, false)
	}
	p.email, p.escaped, p.afterWord = false, false, false
	p.atStart = true
}

func (p *addressParser) encodedWord(value []byte) (length int, ok bool) {
	word, length, ok := parseEncodedWord(value)
	if !ok {
		return 0, false
	}
	decoded, ok := word.decode()
	if !ok {
		return 0, false
	}
	in := &p.name
	if p.state == inComment {
		in = &p.comment
	}
	if p.start < 0 && p.afterWord && p.wordIn == in && strings.EqualFold(p.wordCharset, word.charset) {
		p.word = append(p.word, decoded...)
		return length, true
	}
	p.endWord()
	p.endText()
	p.word, p.wordCharset, p.wordIn = decoded, word.charset, in
	p.wordSpaced = !p.afterWord && p.state != inQuote
	p.afterWord = true
	return length, true
}

func (p *addressParser) endWord() {
	if p.wordIn == nil {
		return
	}
	p.wordIn.add(decodeCharset(p.wordCharset, p.word), p.wordSpaced)
	p.word, p.wordIn = nil, nil
}

func (p *addressParser) endAddress() {
	p.endWord()
	name, mail, comment := p.name.text.String(), p.mail.text.String(), p.comment.text.String()
	hasName, hasMail, hasComment := p.name.pieces > 0, p.mail.pieces > 0, p.comment.pieces > 0
	p.reset()
	a := Address{Name: name, Address: mail}
	switch {
	case !hasName && !hasMail && !hasComment:
		return
	case !hasComment:
	case !hasName:
		a.Name = comment
	case hasMail || strings.ContainsFunc(name, unicode.IsSpace):
		a.Name = name + " (" + comment + ")"
	default:
		// "ana (Ana)": an address without a domain, not a name.
		a = Address{Name: comment, Address: name}
	}
	if p.group != nil {
		p.group.Members = append(p.group.Members, a)
	} else {
		p.list = append(p.list, a)
	}
}

func (p *addressParser) reset() { p.name, p.mail, p.comment = phrase{}, phrase{}, phrase{} }

// startGroup makes what was read the name of a group.
func (p *addressParser) startGroup() {
	p.endWord()
	name, comment := p.name.text.String(), p.comment.text.String()
	if p.name.pieces > 0 && p.mail.pieces > 0 {
		name += " "
	}
	name += p.mail.text.String()
	p.reset()
	p.bareName = name
	switch {
	case comment == "":
	case name == "":
		name = comment
	default:
		name += " (" + comment + ")"
	}
	p.group = &Address{Name: name, Group: true}
}

// endGroup adds the group that is open to the list, unless it has neither a
// name nor members.
func (p *addressParser) endGroup() {
	if p.group == nil {
		return
	}
	if len(p.group.Members) == 0 {
		p.group.Name = p.bareName
	}
	if len(p.group.Members) > 0 || p.bareName != "" {
		p.list = append(p.list, *p.group)
	}
	p.group = nil
}
