package threads

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/LowBloat/LowMail/internal/model"
)

const day = 24 * 3600 * 1000

func links(id string, refs []string, subject string, date int64) Links {
	return NewLinks(id, "", refs, subject, date)
}

// groups is the conversations among items as lists of indexes.
func groups(items []Links) [][]uint32 {
	leaders := Group(items)
	order := make([]uint32, len(items))
	for i := range order {
		order[i] = uint32(i)
	}
	return Conversations(order, func(i uint32) (uint32, bool) { return uint32(leaders[i]), true })
}

func wantThreads(t *testing.T, got, want [][]uint32) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestLinksByReferencesAndInReplyTo(t *testing.T) {
	wantThreads(t, groups([]Links{
		links("a@x", nil, "Plan", 0),
		links("b@x", []string{"<a@x>"}, "Re: Plan", day),
		NewLinks("<c@x>", "<b@x>", nil, "Re: Plan", 2*day),
		links("d@x", nil, "Other", 3*day),
	}), [][]uint32{{0, 1, 2}, {3}})
}

func TestMissingParentsAndBrokenReferences(t *testing.T) {
	// The first message is not in the folder: its two replies still meet.
	wantThreads(t, groups([]Links{
		links("b@x", []string{"root@x"}, "Re: Trip", day),
		links("unrelated@x", nil, "Lunch", day),
		links("c@x", []string{"root@x", "b@x"}, "Re: Trip", 2*day),
		// Only the root is named (a client that keeps one reference).
		links("d@x", []string{"<root@x>"}, "Re: Trip", 3*day),
		// Garbage and empty ids are ignored.
		links("", []string{"", "<>", "  "}, "Lonely", 0),
	}), [][]uint32{{0, 2, 3}, {1}, {4}})
	// The same message twice (a copy) is one conversation.
	wantThreads(t, groups([]Links{links("a@x", nil, "Hi", 0), links("a@x", nil, "Hi", 0)}), [][]uint32{{0, 1}})
	// Messages that name each other in a circle, or themselves.
	wantThreads(t, groups([]Links{
		links("a@x", []string{"b@x"}, "A", 0),
		links("b@x", []string{"a@x", "b@x"}, "B", 0),
	}), [][]uint32{{0, 1}})
	wantThreads(t, groups(nil), [][]uint32{})
}

func TestSubjectFallbackOnlyForRepliesWithoutReferences(t *testing.T) {
	wantThreads(t, groups([]Links{
		links("a@x", nil, "Budget", 0),
		// A reply without references: joins by subject.
		links("b@x", nil, "RE: Budget", day),
		// Same subject, not a reply: a new conversation.
		links("c@x", nil, "Budget", 2*day),
		// A reply too long after anything with this subject.
		links("d@x", nil, "Re: Budget", 3*day+subjectWindowMs+1),
		// A reply with references to elsewhere is not moved by subject.
		links("e@x", []string{"far@x"}, "Re: Budget", 3*day),
		// A forward is not a reply.
		links("f@x", nil, "Fwd: Budget", 3*day),
	}), [][]uint32{{0, 1}, {2}, {3}, {4}, {5}})
	// The nearest earlier message wins, and orphans chain.
	wantThreads(t, groups([]Links{
		links("a@x", nil, "Q", 0),
		links("b@x", nil, "Q", 10*day),
		links("c@x", nil, "Re: Q", 11*day),
		links("d@x", nil, "Re: Q", 12*day),
	}), [][]uint32{{0}, {1, 2, 3}})
	// Replies without any subject do not meet.
	wantThreads(t, groups([]Links{links("a@x", nil, "Re:", 0), links("b@x", nil, "Re: ", 1)}), [][]uint32{{0}, {1}})
}

func TestReplyPrefixes(t *testing.T) {
	for _, s := range []string{"Re: x", "RE[2]: x", "Aw: x", "SV: x", "Res: x", "[list] Re: x", "[a] [b] Re : x", "re(3): x", "回复：x"} {
		if !IsReply(s) {
			t.Errorf("%q is a reply", s)
		}
	}
	for _, s := range []string{"Fwd: x", "Enc: x", "Report: x", "x", "Resumo do dia", "[Re: x", ""} {
		if IsReply(s) {
			t.Errorf("%q is not a reply", s)
		}
	}
}

func TestLongReferenceListsKeepTheRoot(t *testing.T) {
	var refs []string
	for i := range 50 {
		refs = append(refs, fmt.Sprintf("r%d@x", i))
	}
	l := links("me@x", refs, "Re: long", 0)
	if len(l.Refs) != maxRefs || l.Refs[0] != hash("r0@x") || l.Refs[maxRefs-1] != hash("r49@x") {
		t.Errorf("refs: %d", len(l.Refs))
	}
	// Repeated ones count once; reading a hostile list takes no time.
	refs = append(refs, "r1@x", "<r49@x>", "me@x")
	if again := links("me@x", refs, "Re: long", 0); !slices.Equal(again.Refs, l.Refs) {
		t.Errorf("repeated: %v, want %v", again.Refs, l.Refs)
	}
	for i := range 500_000 {
		refs = append(refs, fmt.Sprint(i))
	}
	if l = links("me@x", refs, "Re: long", 0); len(l.Refs) != maxRefs || l.Refs[maxRefs-1] != hash("499999") {
		t.Errorf("hostile: %d", len(l.Refs))
	}
}

func TestConversationsFollowTheListOrder(t *testing.T) {
	// Sorted newest first: 9 (thread 1), 8 (thread 2), 5 (thread 1)...
	thread := func(u uint32) (uint32, bool) {
		switch u {
		case 1, 5, 9:
			return 1, true
		case 2, 8:
			return 2, true
		}
		return 0, false
	}
	wantThreads(t, Conversations([]uint32{9, 8, 7, 5, 2, 1}, thread), [][]uint32{{9, 5, 1}, {8, 2}, {7}})
	wantThreads(t, Conversations(nil, thread), [][]uint32{})
}

func TestGroupSummaries(t *testing.T) {
	items := []model.MessageSummary{
		{MessageID: model.Ptr("c@x"), InReplyTo: model.Ptr("a@x"), Subject: "Re: Plan"},
		{MessageID: model.Ptr("b@x"), Subject: "Other"},
		{MessageID: model.Ptr("a@x"), Subject: "Plan"},
		{Subject: "No id"},
	}
	wantThreads(t, GroupSummaries(items), [][]uint32{{0, 2}, {1}, {3}})
}

func TestThreadResponses(t *testing.T) {
	for text, want := range map[string][][]uint32{
		"(2)(3 6 (4 23)(44 7 96))": {{2}, {3, 6, 4, 23, 44, 7, 96}},
		" ((3)(5))\r\n":            {{3, 5}},
		"()(4294967295)":           {{4294967295}},
		"":                         {},
	} {
		got, ok := ParseThreadResponse(text)
		if !ok {
			t.Errorf("%q refused", text)
		}
		wantThreads(t, got, want)
	}
	for _, text := range []string{"(1 2", "1 2", "(1 x)", "(99999999999)", "(4294967296)", "(1))", ")(", "(١)"} {
		if got, ok := ParseThreadResponse(text); ok {
			t.Errorf("%q read as %v", text, got)
		}
	}
}

func TestCachePerUIDValidity(t *testing.T) {
	var c Cache
	ready := func(path string, validity uint32, order []uint32, want [][]uint32) {
		t.Helper()
		got, ok := c.Ready(path, validity, order)
		if ok != (want != nil) || ok && !reflect.DeepEqual(got, want) {
			t.Errorf("Ready(%s, %d, %v) = %v, %v; want %v", path, validity, order, got, ok, want)
		}
	}
	ready("INBOX", 1, []uint32{1}, nil)
	// A message the server's answer missed stands alone.
	wantThreads(t, c.SetServer("INBOX", 1, [][]uint32{{3, 1}, {2}, {}}, []uint32{4, 3, 1}), [][]uint32{{4}, {3, 1}})
	ready("INBOX", 1, []uint32{3, 2, 1}, [][]uint32{{3, 1}, {2}})
	// A new message: not ready until grouped again.
	ready("INBOX", 1, []uint32{4, 3}, nil)
	// Another UIDVALIDITY: nothing is known.
	ready("INBOX", 2, []uint32{1}, nil)

	if got := c.Missing("Sent", 5, []uint32{1, 2}); !slices.Equal(got, []uint32{1, 2}) {
		t.Errorf("missing %v", got)
	}
	c.AddLinks("Sent", 5, map[uint32]Links{
		1: links("a@x", nil, "A", 0),
		2: links("b@x", []string{"a@x"}, "Re: A", 1),
		9: links("z@x", nil, "Z", 0),
	})
	if got := c.Missing("Sent", 5, []uint32{1, 2}); len(got) != 0 {
		t.Errorf("missing %v", got)
	}
	// 9 left the folder: dropped.
	wantThreads(t, c.Regroup("Sent", 5, []uint32{1, 2}, []uint32{2, 1}), [][]uint32{{2, 1}})
	ready("Sent", 5, []uint32{2, 1}, [][]uint32{{2, 1}})
	ready("Sent", 5, []uint32{9}, nil)
	if !c.TryServer("Sent", 5) {
		t.Error("the server refused nothing yet")
	}
	c.ServerRefused("Sent", 5)
	if c.TryServer("Sent", 5) || !c.TryServer("Sent", 6) {
		t.Error("a refusal is per folder and UIDVALIDITY")
	}
}

func TestCacheStartsOverWhenFull(t *testing.T) {
	var c Cache
	c.AddLinks("Old", 1, map[uint32]Links{1: {}})
	c.AddLinks("INBOX", 1, map[uint32]Links{1: {}})
	many := make(map[uint32]Links, maxLinks)
	for i := range uint32(maxLinks) {
		many[i+2] = Links{}
	}
	c.AddLinks("INBOX", 1, many)
	if n := len(c.Missing("Old", 1, []uint32{1})); n != 1 {
		t.Error("other folders are forgotten")
	}
	if n := len(c.Missing("INBOX", 1, []uint32{1, 2})); n != 0 {
		t.Error("the folder being read is kept")
	}
}
