package threads

import "testing"

func TestThreadName(t *testing.T) {
	for _, c := range [][2]string{
		{"re: hello", "hello"},
		{"re:re: hello", "hello"},
		{"Re: Fwd: [list] Lunch on Friday", "Lunch on Friday"},
		{"fwd[99]:  re[40]: hello", "hello"},
		{": hello", ": hello"},
		{"re:: hello", ": hello"},
		{"re:", ""},
		{"re::", ":"},
		{"", ""},
		{"  hello world  ", "hello world"},
		// Any short word right before a colon is a prefix, an address is not.
		{"Ok: hello", "hello"},
		{"Notes: hello", "Notes: hello"},
		{"12: hello", "12: hello"},
		{"http://example.com", "http://example.com"},
		// Counters, spaces before the colon and prefixes of several words.
		{"Re [2] : hello", "hello"},
		{"re[2][3]: hello", "hello"},
		{"re[2]x: hello", "re[2]x: hello"},
		{"podaj dalej: hello", "hello"},
		{"podaj  dalej: hello", "podaj  dalej: hello"},
		{"Trả lời: xin chào", "xin chào"},
		{"回复: 轉寄: 轉寄", "轉寄"},
		{"İletilen: merhaba", "merhaba"},
		// List tags.
		{"[10] hello", "hello"},
		{"[mailing-list] wg[8]:re:  hello world", "hello world"},
		{"[hello world]", "[hello world]"},
		{"re: fwd[9]: [hello world]", "[hello world]"},
		{"hello [world]", "hello [world]"},
		{" [hello] [world] ", "[hello] [world]"},
		{"[hello [world]", "[hello [world]"},
		{"[]hello [world]", "hello [world]"},
		// The whole forwarded in brackets.
		{"[fwd: hello world]", "hello world"},
		{"re: enc: re[5]: [fwd: hello world]", "hello world"},
		{"[fwd: re: fw: hello world (fwd)]", "hello world"},
		{"[fwd: hello world]: another text", ": another text"},
		{"[fwd: re: fwd:] another text", "another text"},
		{"[fwd hello] world hello", "world hello"},
		{"[fwd: re: re: (fwd)] fwd[6]:re:  fw: (fwd)", ""},
		// Forward marks at the end.
		{"hello (wg) (fwd) (fwd)", "hello"},
		{"(fwd)hello(fwd)", "(fwd)hello"},
		{"hello () (fwd) ()(fwd)", "hello () (fwd) ()"},
		{"(hello)", "(hello)"},
		{")(", ")("},
		{"hello(fwd", "hello(fwd"},
		{"hello(fwd))", "hello(fwd))"},
		{"你好世界 (回覆) (轉寄)", "你好世界 (回覆)"},
		// Bytes that are not text.
		{"re: \xff\xfe[", "\xff\xfe["},
	} {
		if got := ThreadName(c[0]); got != c[1] {
			t.Errorf("ThreadName(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	if got := BaseSubject("RE: ΟΔΟΣ İzmir"); got != "οδος i\u0307zmir" {
		t.Errorf("BaseSubject = %q", got)
	}
}

func FuzzThreadName(f *testing.F) {
	for _, s := range []string{"re[2]: [fwd: x (fwd)] (fwd)", "[:", "]:[", "(", "a [b]: :"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if got := ThreadName(s); len(got) > len(s) {
			t.Errorf("ThreadName(%q) = %q", s, got)
		}
		IsReply(s)
	})
}
