package imapd

import (
	"fmt"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

func testCandidate(raw string, flags ...string) candidate {
	return candidate{seq: 1, Message: testMessage(raw, flags...)}
}

// check fails for each program that does not find the message, or that finds
// it when it starts with a "!".
func check(t *testing.T, c candidate, programs ...string) {
	t.Helper()
	for _, program := range programs {
		keys, negated := strings.CutPrefix(program, "!")
		f, err := parseSearch(wire.NewParser([]byte(keys)))
		if err != nil {
			t.Errorf("%s: %v", keys, err)
		} else if f(&c, highest{seq: 1, uid: 10}) == negated {
			t.Errorf("%s: %t", keys, !negated)
		}
	}
}

func TestSearch(t *testing.T) {
	c := testCandidate("From: =?UTF-8?Q?Jo=C3=A3o?= <joao@x.com>\r\nTo: ana@y.com\r\nCc: Carla <c@z>\r\nBcc: secret@w\r\n"+
		"Subject: Relat\u00f3rio\r\nX-Tag: blue\r\nX-Empty:\r\nDate: Mon, 6 Oct 2025 10:00:00 -0300\r\n\r\nCorpo da mensagem\r\n", `\Seen`, "$Label")
	check(t, c,
		"FROM joão", "FROM JOAO@X.COM", "!FROM ana", "TO ana@", "!TO joao", "CC carla", "BCC secret",
		"SUBJECT RELATÓRIO", "SUBJECT {5}\r\nrelat", `SUBJECT ""`, `BODY "corpo da"`, "!BODY blue",
		"TEXT x-tag", "TEXT blue", "TEXT corpo", "!TEXT nothing",
		"HEADER X-Tag BLUE", `HEADER x-tag ""`, `HEADER X-Empty ""`, `!HEADER X-Missing ""`, "!HEADER X-Tag red",
		"SEEN", "NOT UNSEEN", "UNFLAGGED", "!ANSWERED", "UNANSWERED", "UNDELETED", "UNDRAFT", "!DRAFT",
		"KEYWORD $label", "!UNKEYWORD $Label", "UNKEYWORD $Other", "KEYWORD \\seen",
		"OLD", "!RECENT", "!NEW", "ALL", "()", "1", "*", "!2", "2:*", "uid 10", "UID *", "!UID 11", "UID 99:*",
		"OR FLAGGED SEEN", "(SEEN UID 5:*) SENTON 6-Oct-2025 SINCE 7-Oct-2025", `sentsince "6-Oct-2025" SENTBEFORE 7-Oct-2025`, "!SENTBEFORE 6-Oct-2025",
		"1:* LARGER 10 SMALLER 100000", "!BEFORE 7-Oct-2025", "!LARGER 18446744073709551615")

	c.Recent = true
	check(t, c, "RECENT", "!NEW", "!OLD")
	c.Flags = nil
	check(t, c, "NEW", "UNSEEN")
	// Without a Date field the arrival counts.
	check(t, testCandidate("Subject: x\r\n\r\n"), "SENTON 7-Oct-2025", "!SENTON 6-Oct-2025")
}

// The combinations that the search operators of the client make.
func TestSearchCombinations(t *testing.T) {
	raw := "From: Ana <ana@x.com>\r\nTo: bob@x.com\r\nSubject: Fatura de outubro\r\nDate: Mon, 6 Oct 2025 10:00:00 -0300\r\n" +
		"Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nolá\r\n--b--\r\n"
	size := len(raw)
	check(t, testCandidate(raw, `\Seen`, `\Flagged`),
		"OR FROM carla OR FROM bob FROM ana", "!OR FROM carla OR FROM bob TO carla", "OR (UNSEEN FLAGGED) (SEEN FLAGGED)",
		"NOT (FLAGGED UNSEEN)", "!NOT (FLAGGED SEEN)", `UNDELETED OR FROM "ana" SUBJECT "x" NOT (UNFLAGGED)`, "!NOT ALL", "NOT NOT ALL",
		`HEADER Content-Type "multipart/mixed"`, `!HEADER Content-Type "multipart/alternative"`,
		"UID 1:3,10", "!NOT UID 10",
		// Sizes are strict.
		fmt.Sprint("LARGER ", size-1), fmt.Sprint("!LARGER ", size), fmt.Sprint("SMALLER ", size+1), fmt.Sprint("!SMALLER ", size),
		// BEFORE is without the day, SINCE with it.
		"ON 7-Oct-2025", "SINCE 7-Oct-2025 BEFORE 8-Oct-2025", "!BEFORE 7-Oct-2025", "!SINCE 8-Oct-2025", "!ON 6-Oct-2025",
		// UTF-8 in quotes, as it comes without LITERAL+.
		`BODY "olá"`, "NOT BODY {5}\r\ntchau",
	)

	// How the client looks for attachments: by the type of the message.
	attachments := `OR HEADER Content-Type "multipart/" OR HEADER Content-Type "application/" ` +
		`OR HEADER Content-Type "message/" NOT HEADER Content-Type "text/"`
	for contentType, want := range map[string]bool{
		`multipart/related; type="text/html"; boundary="r"`: true, "image/png": true, "text/plain; charset=utf-8": false, "TEXT/HTML": false,
	} {
		program := attachments
		if !want {
			program = "!" + program
		}
		check(t, testCandidate("Subject: x\r\nContent-Type: "+contentType+"\r\n\r\nx\r\n"), program)
	}
}

func TestSearchErrors(t *testing.T) {
	for program, want := range map[string]string{
		"":                                 "expected atom",
		"FOO":                              "unknown search key FOO",
		"unall":                            "unknown search key UNALL",
		"(SEEN":                            "unterminated search group",
		"(":                                "expected atom",
		"SEEN)":                            "expected atom",
		"NOT":                              "expected space",
		"OR SEEN":                          "expected space",
		"FROM":                             "expected space",
		"SUBJECT ":                         "expected astring",
		"HEADER X":                         "expected space",
		"KEYWORD ":                         "expected atom",
		"ON 31-Feb-2025":                   "invalid date",
		"LARGER x":                         "expected number",
		"UID 0":                            "sequence numbers start at 1",
		"SUBJECT {99999999999999999999}":   "invalid literal length",
		strings.Repeat("NOT ", 65) + "ALL": "search program nested too deeply",
		strings.Repeat("(", 100):           "search program nested too deeply",
	} {
		if _, err := parseSearch(wire.NewParser([]byte(program))); err == nil || err.Error() != want {
			t.Errorf("%.40q: %v, want %q", program, err, want)
		}
	}
	if _, err := parseSearch(wire.NewParser([]byte(strings.Repeat("NOT ", 64) + "ALL"))); err != nil {
		t.Error(err)
	}
}

func TestSort(t *testing.T) {
	message := func(seq uint32, header string) candidate {
		c := testCandidate(header + "\r\n\r\n")
		c.seq = seq
		return c
	}
	messages := []candidate{
		message(1, "From: Zoe <b@x>\r\nTo: x@x\r\nCc: k@x\r\nSubject: Re: beta\r\nDate: 3 Oct 2025 10:00:00 +0000"),
		message(2, "From: Al <C@x>\r\nTo: z@x\r\nSubject: Alpha\r\nDate: 1 Oct 2025 10:00:00 +0000\r\nX-Long: long"),
		message(3, "From: <a@x>\r\nTo: y@x\r\nCc: j@x\r\nSubject: BETA\r\nDate: 2 Oct 2025 10:00:00 +0000"),
		// The arrival counts, 7 October.
		message(4, "From: <a@x>"),
	}
	messages[2].InternalDate = messages[2].InternalDate.AddDate(0, 0, -1)
	for criteria, want := range map[string]string{
		"(ARRIVAL)":              "[3 1 2 4]",
		"(REVERSE ARRIVAL)":      "[1 2 4 3]",
		"(date)":                 "[2 3 1 4]",
		"( REVERSE DATE )":       "[4 1 3 2]",
		"(FROM)":                 "[3 4 1 2]",
		"(FROM REVERSE SIZE)":    "[3 4 1 2]",
		"(TO)":                   "[4 1 3 2]",
		"(CC)":                   "[2 4 3 1]",
		"(SUBJECT DATE)":         "[4 2 3 1]",
		"(REVERSE SUBJECT DATE)": "[3 1 2 4]",
		"(SIZE)":                 "[4 3 1 2]",
	} {
		list, err := parseSortCriteria(wire.NewParser([]byte(criteria)))
		if err != nil {
			t.Fatal(err)
		}
		hits := append([]candidate{}, messages...)
		sortCandidates(hits, list)
		var got []uint32
		for _, c := range hits {
			got = append(got, c.seq)
		}
		if fmt.Sprint(got) != want {
			t.Errorf("%s: %d, want %s", criteria, got, want)
		}
	}
	for criteria, want := range map[string]string{
		"(REVERSE)": "invalid sort criteria", "()": "invalid sort criteria", "(DATE REVERSE)": "invalid sort criteria",
		"(DISPLAYFROM)": "unknown sort key DISPLAYFROM", "DATE": "expected '('",
	} {
		if _, err := parseSortCriteria(wire.NewParser([]byte(criteria))); err == nil || err.Error() != want {
			t.Errorf("%s: %v", criteria, err)
		}
	}
}
