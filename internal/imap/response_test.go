package imap

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func ms(n int64) *int64 { return &n }
func yes() *bool        { b := true; return &b }
func no() *bool         { b := false; return &b }

// parseTests are responses as servers send them, with what they mean.
var parseTests = []struct {
	name, in string
	want     response
}{
	// Status responses and their codes.
	{"greeting", "* OK IMAP4rev1 server ready", &statusData{tag: "*", word: "ok", text: "IMAP4rev1 server ready"}},
	{"preauth", "* PREAUTH ready", &statusData{tag: "*", word: "preauth", text: "ready"}},
	{"tagged", "A0007 OK SELECT completed", &statusData{tag: "A0007", word: "ok", text: "SELECT completed"}},
	{"no text", "A0007 OK", &statusData{tag: "A0007", word: "ok"}},
	{"lower case", "A0007 ok done", &statusData{tag: "A0007", word: "ok", text: "done"}},
	{"bye", "* BYE", &statusData{tag: "*", word: "bye"}},
	{"bye with a reason", "* BYE Autologout; idle for too long", &statusData{tag: "*", word: "bye", text: "Autologout; idle for too long"}},
	{"alert", "* OK [ALERT] Alert!", &statusData{tag: "*", word: "ok", code: code{name: "ALERT"}, text: "Alert!"}},
	{"code without text", "* OK [UIDVALIDITY 3857529045]", &statusData{tag: "*", word: "ok", code: code{"UIDVALIDITY", "3857529045"}}},
	{"unseen", "* OK [UNSEEN 3] Message 3 is first unseen",
		&statusData{tag: "*", word: "ok", code: code{"UNSEEN", "3"}, text: "Message 3 is first unseen"}},
	{"capability code", "* OK [CAPABILITY IMAP4rev1 IDLE SASL-IR] Logged in \xe2\x80\x93 go ahead!",
		&statusData{tag: "*", word: "ok", code: code{"CAPABILITY", "IMAP4rev1 IDLE SASL-IR"}, text: "Logged in \u2013 go ahead!"}},
	{"text in Latin-1", "* OK Willk\xfcommen", &statusData{tag: "*", word: "ok", text: "Willk\uFFFDommen"}},
	{"code the client does not know", "A1 NO [AUTHENTICATIONFAILED] Authentication failed.",
		&statusData{tag: "A1", word: "no", code: code{name: "AUTHENTICATIONFAILED"}, text: "[AUTHENTICATIONFAILED] Authentication failed."}},
	{"bad charset", "A1 NO [BADCHARSET (utf-8 latin1)] error",
		&statusData{tag: "A1", word: "no", code: code{"BADCHARSET", "(utf-8 latin1)"}, text: "error"}},
	{"bracket in a flag", `* OK [PERMANENTFLAGS (\Seen OIB-Seen-[Gmail]/All \*)] Limited`,
		&statusData{tag: "*", word: "ok", code: code{"PERMANENTFLAGS", `(\Seen OIB-Seen-[Gmail]/All \*)`}, text: "Limited"}},
	{"code that never closes", "* OK [UIDNEXT 5 ok", &statusData{tag: "*", word: "ok", text: "[UIDNEXT 5 ok"}},
	{"code with an open parenthesis", "* OK [X (] ok", &statusData{tag: "*", word: "ok", code: code{"X", "("}, text: "[X (] ok"}},

	// Continuations.
	{"go ahead", "+ idling", goAhead{"idling"}},
	{"go ahead without text", "+ ", goAhead{}},
	{"go ahead without a space", "+", goAhead{}},
	{"challenge", "+ eyJzdGF0dXMiOiI0MDEifQ==", goAhead{"eyJzdGF0dXMiOiI0MDEifQ=="}},

	// Capabilities.
	{"capability", "* CAPABILITY IMAP4rev1 XPIG-LATIN auth=Plain", capabilityData{"IMAP4REV1", "XPIG-LATIN", "AUTH=PLAIN"}},
	{"capability of a new server", "* CAPABILITY IMAP4rev2 IDLE ", capabilityData{"IMAP4REV2", "IDLE"}},
	{"enabled", "* ENABLED QRESYNC X-GOOD-IDEA", enabledData{"QRESYNC", "X-GOOD-IDEA"}},
	{"nothing enabled", "* ENABLED", enabledData{}},

	// Searches. Outlook puts a space at the end.
	{"search", "* SEARCH 12345 67890", searchData{{12345, 12345}, {67890, 67890}}},
	{"search, Outlook", "* SEARCH 12345 67890 ", searchData{{12345, 12345}, {67890, 67890}}},
	{"empty search", "* SEARCH", searchData(nil)},
	{"empty search, Outlook", "* SEARCH ", searchData(nil)},
	{"search with a mod-sequence", "* SEARCH 2 5 6 (MODSEQ 917162500)", searchData{{2, 2}, {5, 5}, {6, 6}}},
	{"sort", "* SORT 5 3 4 1 2 (MODSEQ 12)", sortData{5, 3, 4, 1, 2}},
	{"esearch", `* ESEARCH (TAG "A0001") UID COUNT 5 ALL 4:6,21,28`, searchData{{4, 6}, {21, 21}, {28, 28}}},
	{"esearch without a match", `* ESEARCH (TAG "A0001") UID`, searchData(nil)},
	{"esearch, unknown item", `* ESEARCH (TAG "A0001") UID X-NEW (1 2) MIN 3 ALL 3`, searchData{{3, 3}}},
	{"thread", "* THREAD (166)(167)(168)", threadData("(166)(167)(168)")},
	{"no threads", "* THREAD", threadData("")},

	// Counters and removals.
	{"exists", "* 3501 EXISTS", existsData(3501)},
	{"expunge", "* 3501 EXPUNGE", expungeData(3501)},
	{"recent", "* 1 RECENT", otherData{}},
	{"vanished earlier", "* VANISHED (EARLIER) 1,2,8:3", vanishedData{true, []uidRange{{1, 1}, {2, 2}, {3, 8}}}},
	{"vanished", "* VANISHED 405,407,410,425", vanishedData{false, []uidRange{{405, 405}, {407, 407}, {410, 410}, {425, 425}}}},
	{"nothing vanished", "* VANISHED (EARLIER) ", vanishedData{earlier: true}},

	// Folders.
	{"list, Dovecot", `* LIST (\HasNoChildren \Sent) "." INBOX.Sent`,
		listData{attrs: []string{`\HASNOCHILDREN`, `\SENT`}, delimiter: ".", path: "INBOX.Sent"}},
	{"list, Gmail", `* LIST (\All \HasNoChildren) "/" "[Gmail]/All Mail"`,
		listData{attrs: []string{`\ALL`, `\HASNOCHILDREN`}, delimiter: "/", path: "[Gmail]/All Mail"}},
	{"list, no hierarchy", `* LIST () NIL inbox`, listData{path: "INBOX"}},
	{"list, empty delimiter", `* LIST () "" x`, listData{path: "x"}},
	{"list, backslash delimiter", `* LIST (\Noselect) "\\" "a\\b \"c\""`, listData{attrs: []string{`\NOSELECT`}, delimiter: `\`, path: `a\b "c"`}},
	{"list, literal", "* LIST () \"/\" {9}\r\nab \"c\\d\" ", listData{delimiter: "/", path: `ab "c\d" `}},
	{"list, extended data", `* LIST (\Subscribed) "/" "Foo" ("CHILDINFO" ("SUBSCRIBED") "OLDNAME" ("x"))`,
		listData{attrs: []string{`\SUBSCRIBED`}, delimiter: "/", path: "Foo"}},
	{"list, extended data after an atom", `* LIST () "/" Foo ("CHILDINFO" ("SUBSCRIBED"))`, listData{delimiter: "/", path: "Foo"}},
	{"list, name without its quotes", `* LIST () "/" Sent Items`, listData{delimiter: "/", path: "Sent Items"}},
	{"list, name in Latin-1", "* LIST () \"/\" \"Lix\xe3o\"", listData{delimiter: "/", path: "Lix\uFFFDo"}},
	{"lsub", `* LSUB () "/" "Foo"`, listData{delimiter: "/", path: "Foo"}},
	{"status", "* STATUS blurdybloop (MESSAGES 231 UIDNEXT 44292 UNSEEN 4)", folderData{"blurdybloop", 231, 4}},
	{"status, Outlook", `* STATUS "Sent Items" (MESSAGES 107 UNSEEN 0) `, folderData{"Sent Items", 107, 0}},
	{"status, 163.com", `* STATUS "INBOX" ()`, folderData{path: "INBOX"}},
	{"status, name without its quotes", `* STATUS Sent Items (UNSEEN 2 MESSAGES 5)`, folderData{"Sent Items", 5, 2}},
	{"status, more than fits", `* STATUS x (MESSAGES 99999999999)`, folderData{path: "x", messages: 4294967295}},
	{"status without counters", `* STATUS x`, otherData{}},

	// Quota.
	{"quota", `* QUOTA "" (STORAGE 10 512)`, quotaData{10, 512}},
	{"quota, Archiveopteryx", `* QUOTA ""  (STORAGE  10 512)`, quotaData{10, 512}},
	{"quota, several resources", `* QUOTA "User quota" (MESSAGE 5 1000 STORAGE 10 512)`, quotaData{10, 512}},
	{"quota without storage", `* QUOTA "" (MESSAGE 5 1000)`, otherData{}},
	{"quota without resources", `* QUOTA "" ()`, otherData{}},
	{"quota root", `* QUOTAROOT INBOX "" "#Account"`, otherData{}},

	// What the client has no use for.
	{"flags", `* FLAGS (\Answered OIB-Seen-[Gmail]/All \*)`, otherData{}},
	{"namespace", `* NAMESPACE (("INBOX." ".")) NIL (("shared." "." "X-PARAM" ("a" "b")))`, otherData{}},
	{"id", `* ID ("name" "Zimbra" "version" NIL)`, otherData{}},
	{"acl", "* ACL INBOX user lrswipkxtecdan user2 lr", otherData{}},
	{"metadata", "* METADATA \"\" (/shared/vendor {3}\r\nAAA)", otherData{}},
	{"unknown", "* X-GM-SOMETHING (((", otherData{}},
	{"star alone", "*", otherData{}},
	{"empty line", "", nil},
	{"no response at all", "HTTP/1.1 400 Bad Request", nil},

	// FETCH.
	{"flags changed", `* 2 FETCH (FLAGS (\Seen $Label1))`, &fetchData{flags: []string{`\Seen`, "$Label1"}, hasFlags: true}},
	{"an attribute twice", `* 2 FETCH (FLAGS (\Seen a) UID 5 FLAGS (b) UID 6)`, &fetchData{uid: 6, flags: []string{"b"}, hasFlags: true}},
	{"no flags, Surgemail", `* 2 FETCH (UID 5 FLAGS ( ) )`, &fetchData{uid: 5, hasFlags: true}},
	{"mod-sequence", `* 2 FETCH (UID 5 MODSEQ (624140003))`, &fetchData{uid: 5, modSeq: 624140003}},
	{"everything of a row, Dovecot",
		"* 12 FETCH (UID 87567 FLAGS (\\Seen) INTERNALDATE \"06-May-2023 18:48:30 +0200\" RFC822.SIZE 5799845 " +
			`BODYSTRUCTURE ("text" "plain" ("charset" "utf-8") NIL NIL "7bit" 5 1 NIL NIL NIL NIL) ` +
			"BODY[HEADER.FIELDS (DATE FROM)] {14}\r\nSubject: \xe7\r\n\r\n)",
		&fetchData{uid: 87567, flags: []string{`\Seen`}, hasFlags: true, arrived: ms(1683391710000), size: 5799845, files: no(),
			header: []byte("Subject: \xe7\r\n\r\n")}},
	{"header names in quotes, Exchange", "* 1 FETCH (UID 1 BODY[HEADER.FIELDS (\"DATE\" \"X\")] {2}\r\n\r\n)",
		&fetchData{uid: 1, header: []byte("\r\n")}},
	{"day with a space", `* 1 FETCH (INTERNALDATE " 1-Jan-2020 00:00:00 +0000")`, &fetchData{arrived: ms(1577836800000)}},
	{"day with one digit", `* 1 FETCH (INTERNALDATE "1-Jan-2020 00:00:00 +0000")`, &fetchData{arrived: ms(1577836800000)}},
	{"no date", `* 1 FETCH (UID 1 INTERNALDATE NIL)`, &fetchData{uid: 1}},
	{"old header item with two spaces, DavMail", "* 4 FETCH (UID 71372 RFC822.HEADER  {6}\r\nA: b\r\n)",
		&fetchData{uid: 71372, header: []byte("A: b\r\n")}},
	{"no space before the literal", "* 4 FETCH (BODY[]{2}\r\nhi UID 3)", &fetchData{uid: 3, body: []byte("hi")}},
	{"body in quotes", `* 4 FETCH (UID 3 BODY[] "a \"b\"")`, &fetchData{uid: 3, body: []byte(`a "b"`)}},
	{"empty body", `* 4 FETCH (UID 3 BODY[] "")`, &fetchData{uid: 3, body: []byte{}}},
	{"no body", `* 4 FETCH (UID 3 BODY[] NIL)`, &fetchData{uid: 3}},
	{"part of a body", "* 1 FETCH (UID 123 EMAILID (M6d952b5c) THREADID NIL BODY[]<0> {5}\r\nhello)", &fetchData{uid: 123, body: []byte("hello")}},
	{"another section", "* 1 FETCH (UID 3 BODY[TEXT] {3}\r\nfoo BODY[1.HEADER] {3}\r\nbar)", &fetchData{uid: 3}},
	{"unknown attributes", `* 1 FETCH (UID 9 SAVEDATE "01-Jan-2025 12:00:00 +0000" X-GM-LABELS (\Inbox "a (b") X (((1)) NIL {1}` + "\r\n)" + `))`,
		&fetchData{uid: 9}},
	{"binary", "* 1 FETCH (UID 9 BINARY[1] ~{4}\r\n\x00(\")  RFC822.SIZE 7)", &fetchData{uid: 9, size: 7}},
	{"envelope", `* 1 FETCH (ENVELOPE ("Wed, 17 Jul 1996 02:23:25 -0700 (PDT)" "IMAP4rev1 WG" (("Terry Gray" NIL "gray" "cac.washington.edu"))` +
		`(("Terry Gray" NIL "gray" "cac")) ((NIL NIL "imap" "cac")(NIL NIL "x" "y")) NIL NIL NIL NIL "<B27397@cac>") UID 4)`, &fetchData{uid: 4}},
}

func TestParseResponse(t *testing.T) {
	for _, c := range parseTests {
		got, err := parseResponse([]byte(c.in))
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, %v\nwant %#v", c.name, got, err, c.want)
		}
	}
}

func TestParseResponseErrors(t *testing.T) {
	for in, kind := range map[string]string{
		"* 2222222222222222222222222222222222222222222 EXISTS": "EXISTS",
		"* SEARCH 1 x":                     "SEARCH",
		"* SEARCH 1 -2":                    "SEARCH",
		"* SEARCH 4294967296":              "SEARCH",
		"* SORT 1,2":                       "SORT",
		"* ESEARCH ALL 1:x":                "ESEARCH",
		"* ESEARCH (TAG":                   "ESEARCH",
		"* VANISHED 1:":                    "VANISHED",
		"* VANISHED (EARLIER) 1,,2":        "VANISHED",
		"* LIST":                           "LIST",
		`* LIST "/" x`:                     "LIST",
		`* LIST () "/"`:                    "LIST",
		`* LIST () "/" "x`:                 "LIST",
		"* 1 FETCH":                        "FETCH",
		"* 1 FETCH (UID 5":                 "FETCH",
		"* 1 FETCH (UID)":                  "FETCH",
		"* 1 FETCH (UID x)":                "FETCH",
		"* 1 FETCH (UID 4294967296)":       "FETCH",
		`* 1 FETCH (BODY[] "abc)`:          "FETCH",
		"* 1 FETCH (BODY[] {5}\r\nabc)":    "FETCH",
		"* 1 FETCH (BODY[] {5} abc)":       "FETCH",
		"* 1 FETCH (BODY[] {x}\r\nabc)":    "FETCH",
		"* 1 FETCH (BODY[HEADER {3}\r\n )": "FETCH",
		"* 1 FETCH (X (((1)) UID 5)":       "FETCH",
	} {
		r, err := parseResponse([]byte(in))
		if err != syntaxError(kind) {
			t.Errorf("%q: %#v, %v", in, r, err)
		}
	}
}

// Lists nested deeper than any message has are skipped without running out
// of stack, and too many values are refused.
func TestParseHostileNesting(t *testing.T) {
	const deep = 5_000_000
	in := "* 1 FETCH (X " + strings.Repeat("(", deep) + `")" {1}` + "\r\n)" + strings.Repeat(")", deep) + " UID 5)"
	r, err := parseResponse([]byte(in))
	if d, ok := r.(*fetchData); err != nil || !ok || d.uid != 5 {
		t.Errorf("deep: %#v, %v", r, err)
	}
	if r, err := parseResponse([]byte("* 1 FETCH (X " + strings.Repeat("(", deep))); err == nil {
		t.Errorf("never closed: %#v", r)
	}
	if r, err := parseResponse([]byte("* 1 FETCH (X (" + strings.Repeat("()", maxNodes) + ") UID 5)")); err == nil {
		t.Errorf("wide: %#v", r)
	}
}

func TestCodeUIDs(t *testing.T) {
	cases := []struct {
		args     string
		limit    int
		validity uint32
		want     []uint32
	}{
		{"38505 3955", 1, 38505, []uint32{3955}},
		{"38505 304,319:320 3956:3958", 3, 38505, []uint32{3956, 3957, 3958}},
		{"38505 304,319:320 3958:3956", 3, 38505, []uint32{3956, 3957, 3958}},
		{"38505 304 9,3", 2, 38505, []uint32{9, 3}},
		// More than was copied, or nonsense.
		{"38505 304 1:4294967295", 500, 0, nil},
		{"38505 304 x", 5, 0, nil},
		{"x 304 5", 5, 0, nil},
		{"38505", 5, 0, nil},
		{"", 5, 0, nil},
	}
	for _, c := range cases {
		validity, got := code{"COPYUID", c.args}.uids(c.limit)
		if validity != c.validity || !slices.Equal(got, c.want) {
			t.Errorf("%q: %d, %v", c.args, validity, got)
		}
	}
	if got, ok := expand([]uidRange{{1, maxUIDs}, {1, 1}}, maxUIDs); ok || got != nil {
		t.Errorf("too many: %d", len(got))
	}
	if got, ok := expand([]uidRange{{4294967294, 4294967295}}, 2); !ok || !slices.Equal(got, []uint32{4294967294, 4294967295}) {
		t.Errorf("last UIDs: %v, %v", got, ok)
	}
}
