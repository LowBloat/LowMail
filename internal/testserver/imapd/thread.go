package imapd

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/mailparse"
)

// threadByReferences is the answer to THREAD REFERENCES (RFC 5256) for the
// messages that a search has found: "(1 2 (3)(4))(5)", "" for no messages.
func threadByReferences(candidates []candidate, uid bool) string {
	t := threader{byID: map[string]*node{}}
	for i := range candidates {
		t.add(i, &candidates[i])
	}
	roots := t.mergeSubjects(t.roots())
	for _, r := range roots {
		r.sortChildren()
	}
	slices.SortStableFunc(roots, compareNodes)
	var out []byte
	for _, r := range roots {
		out = append(out, '(')
		out = r.append(out, uid)
		out = append(out, ')')
	}
	return string(out)
}

// threader does the steps of the algorithm REFERENCES, which the comments
// count as the RFC does.
type threader struct {
	// nodes are in the order they were made, which decides between threads
	// that nothing else tells apart.
	nodes []*node
	byID  map[string]*node
}

// node is a message in a thread, or a dummy for one that others refer to and
// that is not among the messages.
type node struct {
	// message is nil for a dummy.
	message  *threadMessage
	parent   *node
	children []*node
}

type threadMessage struct {
	*candidate
	sent int64
	// subject is without "Re:" and the like, reply says whether there was any.
	subject string
	reply   bool
}

func (t *threader) node(id string) *node {
	n := t.byID[id]
	if n == nil {
		n = &node{}
		t.nodes = append(t.nodes, n)
		t.byID[id] = n
	}
	return n
}

// add is step 1: it links the message, the one at index i, to those it refers
// to.
func (t *threader) add(i int, c *candidate) {
	meta := c.Data.Meta()
	id, references := threadIDs(c.Data.Header())
	if n := t.byID[id]; id == "" || n != nil && n.message != nil {
		// There is no Message-ID, or another message has it. No message can
		// refer to this one.
		id = fmt.Sprintf("\x00%d", i)
	}
	own := t.node(id)
	own.message = &threadMessage{
		candidate: c,
		sent:      c.sentUnix(),
		subject:   meta.BaseSubject,
		reply:     strings.TrimSpace(mailparse.ThreadName(meta.Subject)) != strings.TrimSpace(meta.Subject),
	}

	var parent *node
	for _, reference := range references {
		n := t.node(reference)
		if parent != nil && n.parent == nil && !n.isAbove(parent) {
			parent.adopt(n)
		}
		parent = n
	}
	// The last reference is the parent, whatever other messages said about
	// this one.
	if parent == nil {
		own.leaveParent()
	} else if !own.isAbove(parent) {
		parent.adopt(own)
	}
}

// threadIDs are the Message-ID of a message and what it refers to: References,
// or else the first id of In-Reply-To.
func threadIDs(header []byte) (id string, references []string) {
	msg, ok := mailparse.ParseHeaders(header)
	if !ok {
		return "", nil
	}
	headers := msg.Headers()
	references = cleanIDs(headers.References())
	if len(references) == 0 {
		references = cleanIDs(headers.InReplyTo())
		references = references[:min(len(references), 1)]
	}
	return cleanID(headers.MessageID()), references
}

// cleanID also takes off the angle brackets that a program wrote twice.
func cleanID(id string) string {
	return strings.TrimSpace(strings.TrimRight(strings.TrimLeft(strings.TrimSpace(id), "<"), ">"))
}

func cleanIDs(ids []string) []string {
	var out []string
	for _, id := range ids {
		if id = cleanID(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// isAbove says whether n is the other node or above it.
func (n *node) isAbove(other *node) bool {
	for ; other != nil; other = other.parent {
		if other == n {
			return true
		}
	}
	return false
}

func (n *node) leaveParent() {
	if n.parent != nil {
		n.parent.children = slices.DeleteFunc(n.parent.children, func(c *node) bool { return c == n })
		n.parent = nil
	}
}

func (n *node) adopt(child *node) {
	child.leaveParent()
	child.parent = n
	n.children = append(n.children, child)
}

// roots are steps 2 to 4: the first messages of the threads, in order.
func (t *threader) roots() []*node {
	var roots []*node
	for _, n := range t.nodes {
		if n.parent == nil {
			roots = append(roots, n)
		}
	}
	var kept []*node
	for _, r := range roots {
		kept = append(kept, r.prune()...)
	}
	for _, r := range kept {
		r.parent = nil
		r.sortChildren()
	}
	slices.SortStableFunc(kept, compareNodes)
	return kept
}

// prune is what takes the place of n without needless dummies: those without
// children go, the others give their place to their children. At the root a
// dummy stays when it holds several messages together.
func (n *node) prune() []*node {
	root := n.parent == nil
	var kept []*node
	for _, c := range n.children {
		kept = append(kept, c.prune()...)
	}
	n.children = kept
	for _, c := range kept {
		c.parent = n
	}
	if n.message == nil && (!root || len(kept) < 2) {
		return kept
	}
	return []*node{n}
}

// first is the message of n or, for a dummy, that of its first child.
func (n *node) first() *threadMessage {
	for n.message == nil {
		if len(n.children) == 0 {
			return nil
		}
		n = n.children[0]
	}
	return n.message
}

func compareNodes(a, b *node) int {
	x, y := a.first(), b.first()
	return cmp.Or(cmp.Compare(x.sent, y.sent), cmp.Compare(x.seq, y.seq))
}

func (n *node) sortChildren() {
	for _, c := range n.children {
		c.sortChildren()
	}
	slices.SortStableFunc(n.children, compareNodes)
}

// mergeSubjects is step 5: threads with the same subject come together.
func (t *threader) mergeSubjects(roots []*node) []*node {
	bySubject := map[string]*node{}
	for _, r := range roots {
		m := r.first()
		if m.subject == "" {
			continue
		}
		old := bySubject[m.subject]
		if old == nil || r.message == nil && old.message != nil || old.first().reply && !m.reply {
			bySubject[m.subject] = r
		}
	}
	var merged []*node
	for _, r := range roots {
		target := r
		if m := r.first(); m.subject != "" {
			target = bySubject[m.subject]
		}
		switch {
		case target == r:
			merged = append(merged, r)
		case target.message == nil && r.message == nil:
			for _, c := range slices.Clone(r.children) {
				target.adopt(c)
			}
		case target.message == nil || r.message != nil && r.message.reply && !target.message.reply:
			target.adopt(r)
		default:
			// Neither is an answer to the other: both go below a new dummy, in
			// the place of the target.
			dummy := &node{}
			subject := r.first().subject
			dummy.adopt(target)
			dummy.adopt(r)
			bySubject[subject] = dummy
			if i := slices.Index(merged, target); i >= 0 {
				merged[i] = dummy
			} else {
				// The target comes later, and joins the dummy then.
				merged = append(merged, dummy)
			}
		}
	}
	return merged
}

// append writes n and what follows it: a single child goes on in the same
// line, several are each in parentheses.
func (n *node) append(out []byte, uid bool) []byte {
	if n.message != nil {
		out = strconv.AppendUint(out, uint64(n.message.number(uid)), 10)
		switch len(n.children) {
		case 0:
			return out
		case 1:
			return n.children[0].append(append(out, ' '), uid)
		}
		out = append(out, ' ')
	}
	for _, c := range n.children {
		out = append(out, '(')
		out = c.append(out, uid)
		out = append(out, ')')
	}
	return out
}
