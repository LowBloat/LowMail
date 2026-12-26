package envelope

import (
	"reflect"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

const sample = "From: =?UTF-8?Q?Jo=C3=A3o_Silva?= <joao@example.com>\r\n" +
	"To: Ana <ana@example.com>, bob@example.com\r\n" +
	"Subject: =?ISO-8859-1?Q?Relat=F3rio?= mensal\r\n" +
	"Date: Mon, 2 Mar 2026 10:00:00 -0300\r\n" +
	"Message-ID: <abc@example.com>\r\n" +
	"X-Priority: 1\r\n" +
	"Disposition-Notification-To: joao@example.com\r\n" +
	"Content-Type: multipart/mixed; boundary=\"b1\"\r\n" +
	"\r\n" +
	"--b1\r\n\r\nSubject: not this one\r\n--b1--\r\n"

func headersOf(t *testing.T, raw string) mailparse.Headers {
	t.Helper()
	m, ok := mailparse.ParseHeaders([]byte(raw))
	if !ok {
		t.Fatalf("no headers in %q", raw)
	}
	return m.Headers()
}

func TestSummaryFromHeaders(t *testing.T) {
	got := SummaryFromHeaders([]byte(sample), Fetched{
		Folder: "INBOX", UID: 1, Size: 100, InternalDate: model.Ptr[int64](5),
		Flags: model.Flags{Seen: true}, HasAttachments: true,
	})
	want := model.MessageSummary{
		UID: 1, Folder: "INBOX", MessageID: model.Text("abc@example.com"), Subject: "Relatório mensal",
		From: []model.Address{model.NewAddress("João Silva", "joao@example.com")},
		To:   []model.Address{model.NewAddress("Ana", "ana@example.com"), model.NewAddress("", "bob@example.com")},
		Cc:   []model.Address{}, Date: 1_772_456_400_000, Size: 100, Flags: model.Flags{Seen: true},
		HasAttachments: true, Priority: model.PriorityHigh,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestSummaryLinks(t *testing.T) {
	s := Summary(headersOf(t, "In-Reply-To: <b@x> <c@x>\r\nReferences: <a@x>\r\n <b@x>\r\n"+
		"List-Unsubscribe: <mailto:leave@x>\r\nCc: team: a@x, b@x;\r\n\r\n"))
	if s.InReplyTo == nil || *s.InReplyTo != "b@x" {
		t.Errorf("InReplyTo = %v", s.InReplyTo)
	}
	if !reflect.DeepEqual(s.References, []string{"a@x", "b@x"}) {
		t.Errorf("References = %q", s.References)
	}
	if !s.ListUnsubscribe || len(s.Cc) != 2 || s.Date != 0 || s.MessageID != nil {
		t.Errorf("got %+v", s)
	}
}

// Broken or missing header fields still give a row, dated by the server.
func TestSummaryOfNothing(t *testing.T) {
	for _, header := range []string{"", "\x00\xff", "no colon\r\n", "Date: soon\r\n\r\n"} {
		s := SummaryFromHeaders([]byte(header), Fetched{Folder: "A", UID: 9, InternalDate: model.Ptr[int64](77)})
		if s.UID != 9 || s.Folder != "A" || s.Date != 77 || s.Subject != "" || s.From == nil || s.To == nil || s.Cc == nil {
			t.Errorf("%q: %+v", header, s)
		}
		if s := SummaryFromHeaders([]byte(header), Fetched{}); s.Date != 0 {
			t.Errorf("%q: date %d without any", header, s.Date)
		}
	}
}

func TestPriority(t *testing.T) {
	for header, want := range map[string]model.Priority{
		"Subject: a\r\n":                          model.PriorityNormal,
		"X-Priority: 1 (Highest)\r\n":             model.PriorityHigh,
		"X-Priority: 2\r\n":                       model.PriorityHigh,
		"X-Priority: 3 (Normal)\r\n":              model.PriorityNormal,
		"X-Priority:\r\n 5\r\n":                   model.PriorityLow,
		"X-Priority: 4\r\nImportance: high\r\n":   model.PriorityLow,
		"X-Priority: 3\r\nImportance: High\r\n":   model.PriorityHigh,
		"X-Priority:\r\nImportance: low\r\n":      model.PriorityLow,
		"Priority: urgent\r\n":                    model.PriorityHigh,
		"Priority: normal\r\n":                    model.PriorityNormal,
		"Priority: Non-Urgent\r\n":                model.PriorityLow,
		"Importance: HIGH\r\n":                    model.PriorityHigh,
		"Importance: H\u0130GH\r\n":               model.PriorityNormal,
		"Importance: low\r\nPriority: urgent\r\n": model.PriorityLow,
	} {
		if got := priority(headersOf(t, header+"\r\n")); got != want {
			t.Errorf("%q: %v, want %v", header, got, want)
		}
	}
}

func TestAddresses(t *testing.T) {
	list := mailparse.ParseAddresses([]byte(`"'Ana'" <ana@x>, "\"Bia\"" < bia@x >, Only a name, team: caio@x;, empty:;`))
	want := []model.Address{
		model.NewAddress("'Ana'", "ana@x"), model.NewAddress("Bia", "bia@x"), model.NewAddress("", "caio@x"),
	}
	if got := Addresses(list); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if got := Addresses(nil); got == nil || len(got) != 0 {
		t.Errorf("Addresses(nil) = %#v, want an empty list", got)
	}
}

func TestParseAndFormatAddress(t *testing.T) {
	for value, want := range map[string]string{
		"joao@example.com":                     "joao@example.com",
		"<joao@example.com>":                   "joao@example.com",
		"=?utf-8?q?Jo=C3=A3o?= <j@x>, other@x": "João <j@x>",
		"\"Silva, João\"\r\n <j@x>\r\n":        "Silva, João <j@x>",
		"j@x\r\nBcc: injected@x":               "j@x",
		"just a name":                          "",
		"":                                     "",
	} {
		a, ok := ParseAddress(value)
		if ok != (want != "") || FormatAddress(a) != want {
			t.Errorf("ParseAddress(%q) = %q, %v; want %q", value, FormatAddress(a), ok, want)
		}
	}
}

func TestDisplayValue(t *testing.T) {
	headers := headersOf(t, "Subject: =?utf-8?q?a?=\r\n =?utf-8?q?b?= c\r\n"+
		"From: =?utf-8?q?Jo=C3=A3o?= <j@x>, k@x\r\n"+
		"To: undisclosed\r\n"+
		"Received: from a\r\n\tby b;\r\n  now\r\n"+
		"X-Word: =?utf-8?q?kept?=\r\n"+
		"X-Latin: caf\xe9\r\n\r\n")
	want := []string{"ab c", "João <j@x>, k@x", "", "from a by b; now", "=?utf-8?q?kept?=", "caf\uFFFD"}
	for i, h := range headers {
		if got := DisplayValue(h); got != want[i] {
			t.Errorf("%s: %q, want %q", h.Name, got, want[i])
		}
	}
}

func TestRawHeader(t *testing.T) {
	headers := headersOf(t, "X-A: first\r\nx-a:  second\r\n \r\n\tline \r\n\r\n")
	if got, ok := RawHeader(headers, "X-A"); !ok || got != "second line" {
		t.Errorf("got %q, %v", got, ok)
	}
	if got, ok := RawHeader(headers, "X-B"); ok || got != "" {
		t.Errorf("got %q, %v for a missing field", got, ok)
	}
}

func TestSubject(t *testing.T) {
	if got := Subject([]byte(sample)); got != "Relatório mensal" {
		t.Errorf("got %q", got)
	}
	if got := Subject([]byte("Subject:\r\n folded\r\n  twice\r\n\r\n")); got != "folded twice" {
		t.Errorf("got %q", got)
	}
	if got := Subject(nil); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestUnfold(t *testing.T) {
	for in, want := range map[string]string{
		"":               "",
		" a ":            "a",
		"a\r\n\tb":       "a b",
		"a\rb\n\n  c \n": "a b c",
		"\r\n":           "",
		"a  b":           "a  b",
	} {
		if got := Unfold(in); got != want {
			t.Errorf("Unfold(%q) = %q, want %q", in, got, want)
		}
	}
	// A line break must not survive in any form: values go in one line.
	if got := Unfold(strings.Repeat("a\r\n", 3)); strings.ContainsAny(got, "\r\n") {
		t.Errorf("got %q", got)
	}
}
