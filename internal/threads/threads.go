// Package threads says which messages of a folder belong together.
//
// Servers that offer THREAD=REFERENCES (RFC 5256) group the folder
// themselves ([ParseThreadResponse] reads their answer). Otherwise [Group]
// links the messages in the engine: a message belongs with every message its
// Message-ID, In-Reply-To and References name (the connected groups of that
// graph; a message whose parent is missing still joins the others through
// the ids they share). As a fallback for clients that send replies without
// those headers, a reply ("Re: x") that names no message joins the nearest
// earlier message with the same base subject, sent at most 30 days before
// it. Nothing else is merged by subject.
//
// A folder's grouping is cached per UIDVALIDITY ([Cache]): the server's
// answer, or the links of every message (ids hashed to 8 bytes), fetched in
// batches the first time and then only for new messages.
package threads

import (
	"cmp"
	"hash/maphash"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/model"
)

const (
	// subjectWindowMs is how far back a reply without references looks for
	// its conversation.
	subjectWindowMs = 30 * 24 * 3600 * 1000
	// maxRefs are the references kept per message: the first (the
	// conversation's start) and the nearest ancestors.
	maxRefs = 20
)

// Links is what threading needs of one message, with the ids hashed.
type Links struct {
	// ID is the hash of the Message-ID; 0 for none.
	ID uint64
	// Refs are the messages it answers: References, then In-Reply-To.
	Refs []uint64
	// Subject is the hash of the base subject (no Re:, Fwd: or list tags); 0
	// for none.
	Subject uint64
	// Reply: the subject says it is a reply.
	Reply bool
	// Date in milliseconds since the epoch.
	Date int64
}

// NewLinks makes the links of a message from its headers; ids may come with
// their angle brackets, and one that is missing is "".
func NewLinks(messageID, inReplyTo string, references []string, subject string, date int64) Links {
	l := Links{ID: hashID(messageID), Reply: IsReply(subject), Date: date}
	// The header of a hostile message can name hundreds of thousands.
	seen := make(map[uint64]bool, min(len(references)+1, maxRefs))
	add := func(id string) {
		if h := hashID(id); h != 0 && h != l.ID && !seen[h] {
			seen[h] = true
			l.Refs = append(l.Refs, h)
		}
	}
	for _, r := range references {
		add(r)
	}
	add(inReplyTo)
	if n := len(l.Refs); n > maxRefs {
		l.Refs = slices.Concat(l.Refs[:1], l.Refs[n-(maxRefs-1):])
	}
	if base := BaseSubject(subject); base != "" {
		l.Subject = hash(base)
	}
	return l
}

// LinksOf is the links of a message whose summary is known.
func LinksOf(m *model.MessageSummary) Links {
	return NewLinks(model.Str(m.MessageID), model.Str(m.InReplyTo), m.References, m.Subject, m.Date)
}

// seed is one for the whole process: the same id gives the same hash in
// every message. Hashes are never stored.
var seed = maphash.MakeSeed()

func hash(s string) uint64 { return maphash.String(seed, s) }

func hashID(raw string) uint64 {
	id := strings.TrimLeft(strings.TrimSpace(raw), "<")
	if id = strings.TrimSpace(strings.TrimRight(id, ">")); id == "" {
		return 0
	}
	return hash(id)
}

// IsReply reports whether the subject starts with a reply prefix, after list
// tags like [team]: Re:, RE[2]:, AW:, Res:...
func IsReply(subject string) bool {
	s := strings.TrimSpace(subject)
	for strings.HasPrefix(s, "[") {
		_, rest, ok := strings.Cut(s, "]")
		if !ok {
			break
		}
		s = strings.TrimSpace(rest)
	}
	colon := strings.IndexAny(s, ":：")
	if colon < 0 {
		return false
	}
	// RE[2], Re(3), Re^2
	return replyWords[strings.TrimRight(lower(strings.TrimSpace(s[:colon])), "0123456789[]()^ ")]
}

// Group groups messages into conversations. It returns, for each message,
// the index of the first message of its conversation (the smallest index).
func Group(items []Links) []int {
	s := make(sets, len(items), len(items)+len(items)/4)
	for i := range s {
		s[i] = i
	}
	byID := make(map[uint64]int, len(items))
	for i, l := range items {
		if l.ID == 0 {
			continue
		}
		if other, ok := byID[l.ID]; ok {
			// The same message twice (a copy): one conversation.
			s.union(i, other)
		} else {
			byID[l.ID] = i
		}
	}
	for i, l := range items {
		for _, r := range l.Refs {
			// A parent not in the folder is a node of its own, so the
			// messages that name it still meet there.
			node, ok := byID[r]
			if !ok {
				node = len(s)
				s = append(s, node)
				byID[r] = node
			}
			s.union(i, node)
		}
	}
	// Fallback: replies that name no message, by subject.
	orphan := func(i int) bool { return items[i].Reply && len(items[i].Refs) == 0 }
	bySubject := map[uint64][]int{}
	for i, l := range items {
		if l.Subject != 0 {
			bySubject[l.Subject] = append(bySubject[l.Subject], i)
		}
	}
	for _, list := range bySubject {
		if !slices.ContainsFunc(list, orphan) {
			continue
		}
		slices.SortFunc(list, func(a, b int) int {
			return cmp.Or(cmp.Compare(items[a].Date, items[b].Date), a-b)
		})
		for w := 1; w < len(list); w++ {
			prev, cur := list[w-1], list[w]
			if orphan(cur) && items[cur].Date-items[prev].Date <= subjectWindowMs {
				s.union(cur, prev)
			}
		}
	}
	leaders := make([]int, len(items))
	for i := range leaders {
		leaders[i] = s.find(i)
	}
	return leaders
}

// sets is a union-find where the smallest index leads its set, so messages
// (added first) lead over the missing parents added after them.
type sets []int

func (s sets) find(x int) int {
	for s[x] != x {
		s[x] = s[s[x]]
		x = s[x]
	}
	return x
}

func (s sets) union(a, b int) {
	a, b = s.find(a), s.find(b)
	s[max(a, b)] = min(a, b)
}

// Conversations groups messages listed in order: each conversation in the
// place of its first message there, its messages in that order. threadOf
// gives a message's conversation id; messages it does not know stand alone.
func Conversations(order []uint32, threadOf func(uid uint32) (uint32, bool)) [][]uint32 {
	index := make(map[uint32]int, len(order))
	out := [][]uint32{}
	for _, uid := range order {
		// A conversation id is a UID of the conversation, so an unknown
		// message's own UID cannot meet another conversation's id.
		id, ok := threadOf(uid)
		if !ok {
			id = uid
		}
		if i, ok := index[id]; ok {
			out[i] = append(out[i], uid)
		} else {
			index[id] = len(out)
			out = append(out, []uint32{uid})
		}
	}
	return out
}

// GroupSummaries finds the conversations among items (search results of
// several folders), as indexes into items, in the order of their first
// message there.
func GroupSummaries(items []model.MessageSummary) [][]uint32 {
	links := make([]Links, len(items))
	order := make([]uint32, len(items))
	for i := range items {
		links[i], order[i] = LinksOf(&items[i]), uint32(i)
	}
	leaders := Group(links)
	return Conversations(order, func(i uint32) (uint32, bool) { return uint32(leaders[i]), true })
}

// ParseThreadResponse reads the answer to UID THREAD: "(1 2 (3)(4 5))(6)"
// gives one list of UIDs per top-level thread. False when the text is not a
// thread list.
func ParseThreadResponse(text string) ([][]uint32, bool) {
	out := [][]uint32{}
	depth := 0
	number, digits := uint64(0), false
	for i := range len(text) + 1 {
		c := byte(' ') // ends a number at the end of the text
		if i < len(text) {
			c = text[i]
		}
		if c >= '0' && c <= '9' {
			number, digits = number*10+uint64(c-'0'), true
			if depth == 0 || number > 1<<32-1 {
				return nil, false
			}
			continue
		}
		if digits {
			last := len(out) - 1
			out[last] = append(out[last], uint32(number))
			number, digits = 0, false
		}
		switch c {
		case '(':
			if depth == 0 {
				out = append(out, nil)
			}
			depth++
		case ')':
			if depth--; depth < 0 {
				return nil, false
			}
		case ' ', '\t', '\r', '\n':
		default:
			return nil, false
		}
	}
	if depth != 0 {
		return nil, false
	}
	return slices.DeleteFunc(out, func(t []uint32) bool { return len(t) == 0 }), true
}
