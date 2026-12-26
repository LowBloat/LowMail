package imapd

import (
	"fmt"
	"strings"
	"testing"
)

func TestThreadByReferences(t *testing.T) {
	// Each message is "id < reference reference | subject", in the order of
	// the dates.
	for _, tt := range []struct {
		name     string
		messages []string
		want     string
	}{
		{"nothing", nil, ""},
		{"one", []string{"a | x"}, "(1)"},
		{"a line and a fork", []string{"a | x", "b < a | Re: x", "c < a b | Re: x", "d < a | Re: x"}, "(1 (2 3)(4))"},
		{"replies to a message that is not here", []string{"b < gone | Re: x", "c < gone | Re: x"}, "((1)(2))"},
		{"a single one of them", []string{"b < gone | Re: x"}, "(1)"},
		{"a missing message in the middle", []string{"a | x", "c < a gone | Re: x"}, "(1 2)"},
		{"the reply comes first", []string{"b < a | Re: x", "a | x"}, "(2 1)"},
		{"no Message-ID", []string{" | x", " | y"}, "(1)(2)"},
		{"the same Message-ID twice", []string{"a | x", "a | y", "b < a | Re: x"}, "(1 3)(2)"},
		{"messages that refer to each other", []string{"a < b | x", "b < a | y"}, "(2 1)"},
		{"a message that refers to itself", []string{"a < a | x"}, "(1)"},
		{"a reply without references", []string{"a | x", "b | Re: x", "c | y"}, "(1 2)(3)"},
		{"the reply before the original", []string{"a | Re: x", "b | x"}, "(2 1)"},
		{"the same subject", []string{"a | x", "b | x", "c | x"}, "((1)(2)(3))"},
		{"two replies without the original", []string{"a | Re: x", "b | Fwd: x"}, "((1)(2))"},
		{"replies to two missing messages", []string{"a < g | Re: x", "b < g | Re: x", "c < h | Re: x", "d < h | Re: x"}, "((1)(2)(3)(4))"},
		{"a reply to a missing thread", []string{"a < g | Re: x", "b < g | Re: x", "c | Re: x"}, "((1)(2)(3))"},
		{"the original after replies to a missing message", []string{"a < g | Re: x", "b < g | Re: x", "c | x"}, "(((1)(2))(3))"},
		{"the last references count", []string{"a | w", "b < a | x", "c | y", "b2 < c b | z"}, "(1 2 4)(3)"},
		{"no subject", []string{"a | ", "b | "}, "(1)(2)"},
	} {
		var list []candidate
		for i, m := range tt.messages {
			head, subject, _ := strings.Cut(m, "|")
			id, references, _ := strings.Cut(head, "<")
			header := fmt.Sprintf("Date: %d Oct 2025 10:00:00 +0000\r\nSubject: %s\r\n", i+1, strings.TrimSpace(subject))
			if id = strings.TrimSpace(id); id != "" {
				header += "Message-ID: <" + id + ">\r\n"
			}
			if fields := strings.Fields(references); len(fields) > 0 {
				header += "References: <" + strings.Join(fields, "> <") + ">\r\n"
			}
			c := testCandidate(header + "\r\n")
			c.seq, c.UID = uint32(i+1), uint32(i+1)
			list = append(list, c)
		}
		if got := threadByReferences(list, true); got != tt.want {
			t.Errorf("%s: %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestThreadIDs(t *testing.T) {
	for header, want := range map[string]string{
		"":                      `"" []`,
		"Message-ID: <a@x>\r\n": `"a@x" []`,
		"Message-ID: <<a@x>>\r\nReferences: <b@x>\r\n <c@x>\r\nIn-Reply-To: <d@x>\r\n": `"a@x" ["b@x" "c@x"]`,
		"References: \r\nIn-Reply-To: <d@x> <e@x>\r\n":                                 `"" ["d@x"]`,
	} {
		id, references := threadIDs([]byte(header + "\r\n"))
		if got := fmt.Sprintf("%q %q", id, references); got != want {
			t.Errorf("%q: %s, want %s", header, got, want)
		}
	}
}

// A long thread, and one whose messages refer to all others, end in time.
func TestThreadHostile(t *testing.T) {
	var list []candidate
	var references strings.Builder
	for i := range 2000 {
		raw := fmt.Sprintf("Message-ID: <%d>\r\nIn-Reply-To: <%d>\r\n\r\n", i, i-1)
		if i%10 == 0 {
			raw = fmt.Sprintf("Message-ID: <%d>\r\nReferences: %s\r\n\r\n", i, references.String())
		}
		fmt.Fprintf(&references, " <%d>", (i*7)%2000)
		c := testCandidate(raw)
		c.seq = uint32(i + 1)
		list = append(list, c)
	}
	got := threadByReferences(list, false)
	if n := len(strings.FieldsFunc(got, func(r rune) bool { return strings.ContainsRune("() ", r) })); n != len(list) {
		t.Errorf("%d messages came back", n)
	}
}
