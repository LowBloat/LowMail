package mailstore

import (
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

func TestHeaderFields(t *testing.T) {
	raw := []byte("Subject: a\r\n b\r\nFrom: x@y\r\n\r\nbody\r\n")
	if got := HeaderEnd(raw); got != 29 {
		t.Errorf("the header ends at %d", got)
	}
	fields := HeaderFields(raw)
	if len(fields) != 2 || !fields[0].Is("subject") || fields[0].Is("subjec") {
		t.Fatalf("%+v", fields)
	}
	if got := string(Unfold(fields[0].Value)); got != "a b" {
		t.Errorf("unfolded: %q", got)
	}
	if got := string(fields[0].Raw); got != "Subject: a\r\n b\r\n" {
		t.Errorf("raw: %q", got)
	}
	// Lines without a colon, a folded line that follows nothing, a field that
	// the message ends in, and LF only.
	fields = HeaderFields([]byte(" lost\nno field\nX-A : 1\n\t2\n\tc: d\nX-B:"))
	if len(fields) != 2 || fields[0].Name != "X-A" || string(fields[0].Raw) != "X-A : 1\n\t2\n\tc: d\n" || fields[1].Name != "X-B" || len(fields[1].Value) != 0 {
		t.Errorf("%q", fields)
	}
}

func TestHeaderEnd(t *testing.T) {
	for raw, want := range map[string]int{
		"": 0, "\r\nbody": 2, "\nbody": 1, "Subject: x\r\n": 12, "Subject: x": 10, "a: b\n\nbody": 6, "a: b\n\r\nbody": 7, "a: b\r\r\n\nx": 8,
	} {
		if got := HeaderEnd([]byte(raw)); got != want {
			t.Errorf("HeaderEnd(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestMeta(t *testing.T) {
	data := NewMessageData([]byte("From: =?UTF-8?Q?Jo=C3=A3o?= <Joao@x.com>\r\nTo: a@b, Team: c@d;\r\nSubject: =?ISO-8859-1?Q?Re:_Promo=E7=E3o?=\r\nDate: Mon, 6 Oct 2025 23:00:00 -0300\r\n\r\nOl\xe1\r\n"))
	meta := data.Meta()
	if meta.Subject != "Re: Promoção" || meta.BaseSubject != "promoção" {
		t.Errorf("subject %q, %q", meta.Subject, meta.BaseSubject)
	}
	if meta.From != "João <Joao@x.com>" || meta.SortFrom != "joao" || meta.To != "<a@b>, <c@d>" || meta.SortTo != "a" || meta.Cc != "" || meta.SortCc != "" {
		t.Errorf("%+v", meta)
	}
	if meta.Sent == nil || meta.Sent.Day != (wire.Date{Year: 2025, Month: time.October, Day: 6}) || meta.Sent.Unix != 1759802400 {
		t.Errorf("sent %+v", meta.Sent)
	}
	if string(data.Text()) != "Ol\xe1\r\n" || !strings.HasSuffix(string(data.Header()), "-0300\r\n\r\n") {
		t.Errorf("%q, %q", data.Header(), data.Text())
	}
	for _, date := range []string{"", "Date: x\r\n", "Date: Mon, 31 Feb 2025 10:00:00 +0000\r\n", "Date: Mon, 6 Oct 2025 25:00:00 +0000\r\n"} {
		if sent := NewMessageData([]byte(date + "Subject: x\r\n\r\n")).Meta().Sent; sent != nil {
			t.Errorf("%q: %+v", date, sent)
		}
	}
}

func TestBodyText(t *testing.T) {
	data := NewMessageData([]byte("Content-Type: multipart/mixed; boundary=b\r\n\r\npreamble\r\n" +
		"--b\r\nContent-Type: text/plain; charset=iso-8859-1\r\n\r\nOL\xc1\r\n" +
		"--b\r\nContent-Type: text/html\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n<p>S=C3=A3o <b>Paulo</b></p>\r\n" +
		"--b\r\nContent-Type: message/rfc822\r\n\r\nSubject: inner\r\n\r\nThe ATTACHED text\r\n" +
		"--b\r\nContent-Type: application/pdf\r\n\r\nBINARY\r\n--b--\r\n"))
	text := data.BodyText()
	for _, want := range []string{"olá\n", "são paulo", "the attached text\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in %q", want, text)
		}
	}
	for _, no := range []string{"preamble", "<b>", "binary", "inner"} {
		if strings.Contains(text, no) {
			t.Errorf("%q is in %q", no, text)
		}
	}
	if got := NewMessageData(nil).BodyText(); got != "" {
		t.Errorf("nothing: %q", got)
	}
}

func TestEnvelope(t *testing.T) {
	for _, tt := range []struct{ header, want string }{
		{
			"From: \"Silva, Maria\" <maria@x.com>\r\nTo: a@b.c, =?UTF-8?Q?Jo=C3=A3o?= <joao@d.e>\r\nCc: undisclosed-recipients:;\r\nSubject: Hi\r\n\r\n",
			`(NIL "Hi" (("Silva, Maria" NIL "maria" "x.com")) (("Silva, Maria" NIL "maria" "x.com")) (("Silva, Maria" NIL "maria" "x.com")) ((NIL NIL "a" "b.c")("=?UTF-8?Q?Jo=C3=A3o?=" NIL "joao" "d.e")) NIL NIL NIL NIL)`,
		},
		{"", "(NIL NIL NIL NIL NIL NIL NIL NIL NIL NIL)"},
		{
			// The first field of a name counts, an empty one is there, and a
			// quote needs a literal.
			"Subject:\r\nSubject: second\r\nSender: s@x\r\nFrom: f@x\r\nReply-To: ,\r\nMessage-ID: <a\"b@x>\r\n",
			"(NIL \"\" ((NIL NIL \"f\" \"x\")) ((NIL NIL \"s\" \"x\")) ((NIL NIL \"f\" \"x\")) NIL NIL NIL NIL {7}\r\n<a\"b@x>)",
		},
	} {
		if got := string(appendEnvelope(nil, []byte(tt.header))); got != tt.want {
			t.Errorf("%q:\n got %s\nwant %s", tt.header, got, tt.want)
		}
	}
}

func TestEnvelopeAddresses(t *testing.T) {
	for value, want := range map[string]string{
		"ana@x.com (Ana \u00e1)":            "Ana \u00e1|ana|x.com",
		"ana@x.com ()":                      "|ana|x.com",
		"ana@x.com (Ana":                    "|ana|x.com",
		`"A \"B\" (c)" <a@b>`:               `A "B" (c)|a|b`,
		`Ana (home, x) <a@b>`:               "Ana|a|b",
		"<@relay.example,@two:a@b>":         "|a|b",
		"Ana <a@b":                          "Ana|a|b",
		"Ana <>":                            "",
		"  ,;, ":                            "",
		"root":                              "|root|MISSING_DOMAIN",
		"a b @ c":                           "|ab|c",
		"Team: Ana <a@b>, c@d; e@f":         "Ana|a|b;|c|d;|e|f",
		`"x@y" <a@b@c>`:                     "x@y|a@b|c",
		"Ana <a@b>, , =?utf-8?q?B?= <c@d> ": "Ana|a|b;=?utf-8?q?B?=|c|d",
		"\xff <a\xff@b>":                    "\xff|a\xff|b",
		"\xff a\xff@b":                      "|\xffa\xff|b",
	} {
		var got []string
		for _, a := range parseAddresses([]byte(value)) {
			got = append(got, string(a.name)+"|"+string(a.mailbox)+"|"+string(a.host))
		}
		if joined := strings.Join(got, ";"); joined != want {
			t.Errorf("%q: got %q, want %q", value, joined, want)
		}
	}
}

func TestBodyStructure(t *testing.T) {
	for _, tt := range []struct{ name, raw, extended, body string }{
		{
			"attachment",
			"Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nhello\r\n--b\r\nContent-Type: application/pdf; name=\"x.pdf\"\r\nContent-Disposition: attachment; filename=\"x.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\nAAAA\r\n--b--\r\n",
			`(("TEXT" "PLAIN" ("CHARSET" "utf-8") NIL NIL "7BIT" 5 1 NIL NIL NIL NIL)("APPLICATION" "PDF" ("NAME" "x.pdf") NIL NIL "BASE64" 4 NIL ("attachment" ("filename" "x.pdf")) NIL NIL) "MIXED" ("BOUNDARY" "b") NIL NIL NIL)`,
			`(("TEXT" "PLAIN" ("CHARSET" "utf-8") NIL NIL "7BIT" 5 1)("APPLICATION" "PDF" ("NAME" "x.pdf") NIL NIL "BASE64" 4) "MIXED")`,
		},
		{
			"no fields at all", "\r\na\r\nb",
			`("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" 4 2 NIL NIL NIL NIL)`,
			`("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" 4 2)`,
		},
		{
			"nothing", "",
			`("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" 0 0)`,
			`("TEXT" "PLAIN" ("CHARSET" "us-ascii") NIL NIL "7BIT" 0 0)`,
		},
		{
			"attached message",
			"Content-Type: message/rfc822\r\nContent-ID: <i>\r\nContent-Description: d\r\n\r\nSubject: in\r\n\r\nx\r\n",
			"(\"MESSAGE\" \"RFC822\" NIL \"<i>\" \"d\" \"7BIT\" 18 (NIL \"in\" NIL NIL NIL NIL NIL NIL NIL NIL) (\"TEXT\" \"PLAIN\" (\"CHARSET\" \"us-ascii\") NIL NIL \"7BIT\" 3 1 NIL NIL NIL NIL) 3 NIL NIL NIL NIL)",
			"(\"MESSAGE\" \"RFC822\" NIL \"<i>\" \"d\" \"7BIT\" 18 (NIL \"in\" NIL NIL NIL NIL NIL NIL NIL NIL) (\"TEXT\" \"PLAIN\" (\"CHARSET\" \"us-ascii\") NIL NIL \"7BIT\" 3 1) 3)",
		},
	} {
		meta := NewMessageData([]byte(tt.raw)).Meta()
		if got := string(meta.BodyStructure); got != tt.extended {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.extended)
		}
		if got := string(meta.Body); got != tt.body {
			t.Errorf("%s:\n got %s\nwant %s", tt.name, got, tt.body)
		}
	}
}

// Whatever a client appends has a header, a text and an answer to FETCH.
func FuzzMessageData(f *testing.F) {
	for _, seed := range []string{
		"", "\n", "a", "From: \"", "From: (((<", "To: \\", "Content-Type: multipart/mixed; boundary=\r\n\r\n--\r\n--",
		"Content-Type: message/rfc822\r\n\r\nContent-Type: message/rfc822\r\n\r\n", "Date: 99 Foo 99999 99:99:99 +9999\r\n\r\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		data := NewMessageData(raw)
		if len(data.Header())+len(data.Text()) != len(raw) {
			t.Error("the header and the text are the whole message")
		}
		data.BodyText()
		for _, field := range HeaderFields(raw) {
			DecodeText(field.Value)
		}
		for _, answer := range [][]byte{data.Meta().Envelope, data.Meta().BodyStructure, data.Meta().Body} {
			if answer[0] != '(' || answer[len(answer)-1] != ')' {
				t.Errorf("%q", answer)
			}
		}
	})
}
