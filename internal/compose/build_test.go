package compose

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
)

var me = model.Address{Name: new("Me"), Email: "me@example.com"}

func build(t *testing.T, draft model.Draft, files ...model.ResolvedAttachment) string {
	t.Helper()
	built, err := Build(&draft, me, files, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkRaw(t, built.Raw)
	return string(built.Raw)
}

var encodedWord = regexp.MustCompile(`=\?[^? ]+\?[QB]\?[^? ]*\?=`)

// checkRaw checks what every server and reader needs of a message.
func checkRaw(t *testing.T, raw []byte) {
	t.Helper()
	s := string(raw)
	if n := strings.Count(s, "\r\n"); strings.Count(s, "\r") != n || strings.Count(s, "\n") != n {
		t.Errorf("a bare CR or LF in %.500q", s)
	}
	if strings.Contains(s, "\x00") {
		t.Errorf("a NUL in %.500q", s)
	}
	head, _, _ := strings.Cut(s, "\r\n\r\n")
	for line := range strings.SplitSeq(s, "\r\n") {
		if len(line) > 998 {
			t.Errorf("a line of %d characters: %.200q", len(line), line)
		}
	}
	for line := range strings.SplitSeq(head, "\r\n") {
		words := encodedWord.FindAllString(line, -1)
		if strings.TrimSpace(line) == "" || !utf8.ValidString(line) || len(words) > 0 && len(line) > maxEncodedLine {
			t.Errorf("header line %q", line)
		}
		for _, w := range words {
			if len(w) > maxWord {
				t.Errorf("encoded word %q", w)
			}
		}
	}
}

func fieldNames(raw string) []string {
	head, _, _ := strings.Cut(raw, "\r\n\r\n")
	var names []string
	for line := range strings.SplitSeq(head, "\r\n") {
		if line[0] != ' ' && line[0] != '\t' {
			name, _, _ := strings.Cut(line, ":")
			names = append(names, name)
		}
	}
	return names
}

func TestNoHeaderInjection(t *testing.T) {
	raw := build(t, model.Draft{
		To:      []model.Address{{Name: new("Eve\r\nBcc: x@evil.example"), Email: "a@example.com"}},
		Subject: "Hi\r\nBcc: victim@example.com",
		Text:    "body",
	})
	if strings.Contains(raw, "\r\nBcc:") {
		t.Error(raw)
	}

	const evil = "x\r\nBcc: v@evil.example\r\n\r\n<b>\n--b\rX: \x00y\t>"
	draft := model.Draft{
		To:             []model.Address{{Name: new(evil), Email: evil}},
		Cc:             []model.Address{{Name: new(evil + "é"), Email: "a@b" + evil}},
		Bcc:            []model.Address{{Email: evil}},
		ReplyTo:        []model.Address{{Name: new(strings.Repeat(evil, 20)), Email: evil + "é"}},
		Subject:        evil,
		Text:           evil,
		HTML:           new(evil + `<img src="data:image/x` + evil + `;base64,AAAA">`),
		InReplyTo:      new(evil),
		References:     []string{evil, "ok@x", "<", strings.Repeat("a", 2000)},
		MessageID:      new(evil),
		RequestReceipt: true,
	}
	file := model.ResolvedAttachment{Filename: evil, ContentType: "text/plain\r\nBcc: v@evil.example; a=\"b\r\nBcc: x\"", Bytes: []byte(evil)}
	inline := file
	inline.Inline, inline.ContentID = true, new(evil)
	for _, from := range []model.Address{{Email: "me@example.com"}, {Name: new(evil), Email: evil}, {}} {
		built, err := Build(&draft, from, []model.ResolvedAttachment{file, inline}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		checkRaw(t, built.Raw)
		want := "From Subject Message-ID Date User-Agent To Cc Bcc Reply-To References Disposition-Notification-To MIME-Version Content-Type"
		if got := strings.Join(fieldNames(string(built.Raw)), " "); got != want {
			t.Errorf("fields %s", got)
		}
	}
	checkRaw(t, BuildInviteReply(InviteReply{From: me, To: model.Address{Name: new(evil), Email: evil}, Subject: evil, Text: evil, Calendar: evil, InReplyTo: evil}).Raw)
	checkRaw(t, BuildReceipt(&model.Message{MessageSummary: model.MessageSummary{Subject: evil, MessageID: new(evil)}}, me, model.Address{Email: evil}).Raw)
}

func TestBuildAndReadBack(t *testing.T) {
	draft := model.Draft{
		To:       []model.Address{{Name: new("Ana Souza"), Email: "ana@example.com"}},
		Bcc:      []model.Address{{Email: "secret@example.com"}},
		Subject:  "Relatório de março",
		HTML:     new(`<p>Olá <b>Ana</b> <img src="data:image/png;base64,iVBORw0KGgo="></p>`),
		Priority: model.PriorityHigh,
	}
	file := model.ResolvedAttachment{Filename: "nota.txt", ContentType: "text/plain", Bytes: []byte("oi")}
	raw := build(t, draft, file)
	if strings.Contains(raw, "secret@example.com") {
		t.Error("the Bcc shows")
	}
	m := readBack(t, []byte(raw))
	if m.Subject != "Relatório de março" || m.Priority != model.PriorityHigh || !strings.Contains(*m.HTML, "data:image/png;base64") || !strings.Contains(*m.Text, "Olá") {
		t.Errorf("read %+v", m)
	}
	var files []string
	for _, a := range m.Attachments {
		if !a.Inline {
			files = append(files, a.Filename)
		}
	}
	if len(files) != 1 || files[0] != "nota.txt" {
		t.Errorf("files %q", files)
	}
	copied, err := Build(&draft, me, []model.ResolvedAttachment{file}, true, nil)
	if err != nil || !strings.Contains(string(copied.Raw), "secret@example.com") {
		t.Errorf("the copy has no Bcc: %v", err)
	}
}

// The HTML the editor writes: inline styles, list items without paragraphs,
// the signature block and a pasted image.
func TestEditorHTML(t *testing.T) {
	raw := build(t, model.Draft{To: []model.Address{{Email: "ana@example.com"}}, Subject: "Oi", HTML: new(`<p style="text-align: center;">Olá <strong>Ana</strong></p>` +
		`<p style="margin-left: 40px;"><span style="color: #b42318; font-size: 24px;">vermelho</span></p>` +
		`<ul><li>um</li><li>dois</li></ul>` +
		`<p><img src="data:image/png;base64,iVBORw0KGgo=" alt=""></p><p><br></p>` +
		`<div class="lm-signature"><p>-- <br>Fábio</p></div>`)})
	if !strings.Contains(raw, "multipart/related") || !strings.Contains(raw, "Content-ID: <") || strings.Contains(raw, "data:image/png") {
		t.Error(raw)
	}
	m := readBack(t, []byte(raw))
	for _, want := range []string{"data:image/png;base64", "text-align: center", "color: #b42318", "lm-signature"} {
		if !strings.Contains(*m.HTML, want) {
			t.Errorf("no %q in %s", want, *m.HTML)
		}
	}
	for _, want := range []string{"Olá", "Ana", "vermelho", "Fábio"} {
		if !strings.Contains(*m.Text, want) {
			t.Errorf("no %q in %s", want, *m.Text)
		}
	}
}

// structure writes the types of a part and those in it.
func structure(p *mailparse.Part) string {
	s := "none"
	if ct := p.ContentType(); ct != nil {
		s = ct.Subtype
	}
	if len(p.Children()) == 0 {
		return s
	}
	var in []string
	for _, child := range p.Children() {
		in = append(in, structure(child))
	}
	return s + "[" + strings.Join(in, " ") + "]"
}

func TestStructure(t *testing.T) {
	image := model.ResolvedAttachment{Filename: "logo.png", ContentType: "image/png", Bytes: []byte{1}, Inline: true, ContentID: new("logo@x")}
	pdf := model.ResolvedAttachment{Filename: "a.pdf", ContentType: "application/pdf", Bytes: []byte{1}}
	withImage := new(`<img src="cid:logo@x">`)
	for _, c := range []struct {
		html  *string
		files []model.ResolvedAttachment
		want  string
	}{
		{nil, nil, "plain"},
		{new("<p>x</p>"), nil, "alternative[plain html]"},
		{withImage, []model.ResolvedAttachment{image}, "alternative[plain related[html png]]"},
		{withImage, []model.ResolvedAttachment{image, pdf}, "mixed[alternative[plain related[html png]] pdf]"},
		{nil, []model.ResolvedAttachment{pdf, image}, "mixed[plain pdf png]"},
		// An image the text no longer shows is a file.
		{new("<p>x</p>"), []model.ResolvedAttachment{image}, "mixed[alternative[plain html] png]"},
		{new(`<img src='data:image/gif;base64,AAAA'><img src="data:image/png;base64,?"> data:image/gif;base64,AAAA`), nil, "alternative[plain related[html gif]]"},
	} {
		raw := build(t, model.Draft{HTML: c.html, Text: "x"}, c.files...)
		msg, ok := mailparse.Parse([]byte(raw))
		if !ok {
			t.Fatal("not a message")
		}
		if got := structure(msg.Part(0)); got != c.want {
			t.Errorf("got %s, want %s", got, c.want)
		}
	}
}

func TestSubjectAndNames(t *testing.T) {
	for _, s := range []string{
		"", "Hi", " ", "  two  spaces  ", "tab\there", "ends in space ", "Relatório", "=?utf-8?q?not_encoded?=", `a "quoted" \ back`, "a_b=c?",
		strings.Repeat("palavra ", 40) + "fim", strings.Repeat("x", 77), strings.Repeat("x", 78), strings.Repeat("x", 3000), strings.Repeat("日本語", 200),
		strings.Repeat("👩‍👩‍👧", 40), strings.Repeat("é ", 100) + "é", "a, b; c <d@e>", "ação" + strings.Repeat(" abc", 60),
	} {
		m := readBack(t, []byte(build(t, model.Draft{Subject: s, To: []model.Address{{Name: &s, Email: "a@example.com"}, {Email: "b@example.com"}}})))
		if want := strings.TrimSpace(s); m.Subject != want {
			t.Errorf("subject %q, want %q", m.Subject, want)
		}
		if len(m.To) != 2 || m.To[0].Email != "a@example.com" || m.To[1].Email != "b@example.com" {
			t.Errorf("to %q for %q", emails(m.To), s)
			continue
		}
		if got, want := strings.TrimSpace(model.Str(m.To[0].Name)), strings.TrimSpace(s); got != want {
			t.Errorf("name %q, want %q", got, want)
		}
	}
}

func TestExactHeader(t *testing.T) {
	raw := build(t, model.Draft{
		Subject:    "Relatório de março",
		To:         []model.Address{{Name: new(`Ana "A" Souza`), Email: "ana@example.com"}, {Name: new("João"), Email: "joao@example.com"}, {Email: "c@example.com"}},
		MessageID:  new("id@example.com"),
		InReplyTo:  new("<p@example.com>"),
		References: []string{"o@example.com", "p@example.com"},
		Priority:   model.PriorityHigh,
		Text:       "Olá\nfim",
	})
	raw = regexp.MustCompile(`Date: [^\r]*`).ReplaceAllString(raw, "Date: D")
	raw = regexp.MustCompile(`User-Agent: [^\r]*`).ReplaceAllString(raw, "User-Agent: U")
	raw = strings.TrimSuffix(raw, "\r\n")
	want := strings.ReplaceAll(`From: "Me" <me@example.com>
Subject: =?utf-8?B?UmVsYXTDs3JpbyBkZSBtYXLDp28=?=
Message-ID: <id@example.com>
Date: D
User-Agent: U
To: "Ana \"A\" Souza" <ana@example.com>, =?utf-8?B?Sm/Do28=?=
 <joao@example.com>, <c@example.com>
In-Reply-To: <p@example.com>
References: <o@example.com> <p@example.com>
X-Priority: 1 (Highest)
Importance: high
MIME-Version: 1.0
Content-Type: text/plain; charset="utf-8"
Content-Transfer-Encoding: quoted-printable

Ol=C3=A1
fim`, "\n", "\r\n")
	if raw != want {
		t.Errorf("got\n%s\nwant\n%s", raw, want)
	}
}

func TestIDs(t *testing.T) {
	for id, keep := range map[string]bool{"a@x": true, "<a@x>": true, "": false, "a b@x": false, "é@x": false, "a\n@x": false, strings.Repeat("a", 2000): false} {
		built, err := Build(&model.Draft{MessageID: &id}, model.Address{Email: "me@exämple.com"}, nil, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if (built.MessageID == "a@x") != keep || !keep && !strings.HasSuffix(built.MessageID, "@xn--exmple-cua.com") {
			t.Errorf("%.20q became %q", id, built.MessageID)
		}
		if got := model.Str(readBack(t, built.Raw).MessageID); got != built.MessageID {
			t.Errorf("the message has %q, not %q", got, built.MessageID)
		}
	}
	for email, want := range map[string]string{"a@Example.com": "example.com", "": "lowmail.local", "a@": "lowmail.local", "a@b c": "lowmail.local", "a@[127.0.0.1]": "[127.0.0.1]"} {
		if got := domainOf(email); got != want {
			t.Errorf("%q: %q, want %q", email, got, want)
		}
	}
}

func TestFileNames(t *testing.T) {
	for _, name := range []string{
		"a.pdf", "relatório de março.pdf", `we"ird name.txt`, "it's 100%.txt", "a;b=c.txt", strings.Repeat("日本語", 80) + ".docx",
		strings.Repeat("long name ", 30) + ".zip", strings.Repeat("x", 300) + ".bin", strings.Repeat("y", 2000) + ".bin", "a\tb",
	} {
		raw := build(t, model.Draft{Text: "x"}, model.ResolvedAttachment{Filename: name, ContentType: "application/x-thing", Bytes: []byte("x")})
		if got := readBack(t, []byte(raw)).Attachments[0].Filename; got != name {
			t.Errorf("got %q, want %q", got, name)
		}
	}
}

func TestContentTypes(t *testing.T) {
	for in, want := range map[string]string{
		"image/png":                          "image/png",
		"Text/Plain; charset=ISO-8859-1":     `text/plain; charset="ISO-8859-1"; name="f"`,
		"text/x; name=other; boundary=b":     `text/x; name="f"`,
		"":                                   "application/octet-stream",
		"pdf":                                "application/octet-stream",
		"a b/c":                              "application/octet-stream",
		"multipart/mixed; boundary=x":        "application/octet-stream",
		"text/html\r\nX-Evil: 1":             "text/html",
		"é/x":                                "application/octet-stream",
		strings.Repeat("a", 5000) + "/plain": "application/octet-stream",
	} {
		raw := build(t, model.Draft{Text: "x"}, model.ResolvedAttachment{Filename: "f", ContentType: in, Bytes: []byte("x")})
		if !strings.Contains(raw, "\r\nContent-Type: "+want) || strings.Contains(raw, "X-Evil") {
			t.Errorf("%.40q: %s", in, raw)
		}
	}
}

// A file arrives as it was, whatever is in it.
func TestFilesKeepTheirBytes(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	pieces := []string{"a", " ", "\t", "\r", "\n", "\r\n", "=", "é", "\x00", "\xff", ".", "\r\n.\r\n", "From ", strings.Repeat("long", 30), "--"}
	for range 2000 {
		var data strings.Builder
		for range r.IntN(12) {
			data.WriteString(pieces[r.IntN(len(pieces))])
		}
		contentType := []string{"text/plain", "application/pdf", "text/csv"}[r.IntN(3)]
		raw := build(t, model.Draft{Text: "x"}, model.ResolvedAttachment{Filename: "f", ContentType: contentType, Bytes: []byte(data.String())})
		msg, _ := mailparse.Parse([]byte(raw))
		if got := msg.Attachments()[0].Decoded(); string(got) != data.String() {
			t.Fatalf("got %q, want %q in\n%s", got, data.String(), raw)
		}
	}
}

// Text comes back as it was, but for the ends of its lines.
func TestTextComesBack(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	pieces := []string{"a", " ", "\t", "\r", "\n", "\r\n", "=", "é", "日本", "\x00", ".", "\n.\n", "From ", strings.Repeat("long ", 30), strings.Repeat("x", 76), "--", "\x7f"}
	for range 2000 {
		var b strings.Builder
		for range 1 + r.IntN(12) {
			b.WriteString(pieces[r.IntN(len(pieces))])
		}
		raw := build(t, model.Draft{Text: b.String()})
		msg, _ := mailparse.Parse([]byte(raw))
		got, _ := msg.Part(0).Text()
		if newlines.Replace(got) != newlines.Replace(b.String()) {
			t.Fatalf("got %q, want %q in\n%s", got, b.String(), raw)
		}
		_, body, _ := strings.Cut(raw, "\r\n\r\n")
		for line := range strings.SplitSeq(body, "\r\n") {
			if len(line) > 76 && !strings.Contains(raw, "Encoding: 7bit") || len(line) > 78 {
				t.Fatalf("line %q", line)
			}
		}
	}
}

func TestAttachedMessage(t *testing.T) {
	original := "Subject: Olá\nFrom: a@example.com\n\nCaf\u00e9\n"
	raw := build(t, model.Draft{Text: "x"}, model.ResolvedAttachment{Filename: "m.eml", ContentType: "Message/RFC822; charset=x", Bytes: []byte(original)})
	if !strings.Contains(raw, strings.ReplaceAll(original, "\n", "\r\n")) || strings.Count(raw, "Content-Transfer-Encoding: 8bit\r\n") != 2 {
		t.Errorf("got %s", raw)
	}
	if got := readBack(t, []byte(raw)).Attachments[0]; got.ContentType != "message/rfc822" || got.Filename != "m.eml" {
		t.Errorf("read %+v", got)
	}
	raw = build(t, model.Draft{Text: "x"}, model.ResolvedAttachment{Filename: "m.eml", ContentType: "message/rfc822", Bytes: []byte("Subject: x\n\nCaf=C3=A9 \n")})
	if !strings.Contains(raw, "Content-Transfer-Encoding: 7bit\r\n\r\nSubject: x\r\n\r\nCaf=C3=A9 \r\n") || strings.Contains(raw, "8bit") {
		t.Errorf("got %s", raw)
	}
}

func TestInternationalAddresses(t *testing.T) {
	raw := build(t, model.Draft{ReplyTo: []model.Address{{Name: new("Zoë"), Email: "zoe@exämple.com"}}})
	if head, _, _ := strings.Cut(raw, "\r\n\r\n"); !isASCII(head) || !strings.Contains(head, "<zoe@xn--exmple-cua.com>") {
		t.Error(head)
	}
}

func TestInviteReply(t *testing.T) {
	calendar := "BEGIN:VCALENDAR\r\nMETHOD:REPLY\r\nBEGIN:VEVENT\r\nUID:1\r\nSUMMARY:Almoço\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	built := BuildInviteReply(InviteReply{From: me, To: model.Address{Email: "org@example.com"}, Subject: "Accepted: Almoço", Text: "Me accepted.", Calendar: calendar, InReplyTo: "inv@example.com"})
	checkRaw(t, built.Raw)
	msg, _ := mailparse.Parse(built.Raw)
	if got := structure(msg.Part(0)); got != "alternative[plain calendar]" {
		t.Errorf("structure %s", got)
	}
	part := msg.Part(2)
	if text, _ := part.Text(); text != calendar || !bytes.Contains(built.Raw, []byte(`Content-Type: text/calendar; method="REPLY"; charset="utf-8"`)) {
		t.Errorf("calendar %q", text)
	}
	m := readBack(t, built.Raw)
	if model.Str(m.InReplyTo) != "inv@example.com" || len(m.References) != 1 || emails(m.To) != "org@example.com" || model.Str(m.MessageID) != built.MessageID {
		t.Errorf("%+v", m)
	}
	if raw := string(BuildInviteReply(InviteReply{From: me}).Raw); strings.Contains(raw, "In-Reply-To") || strings.Contains(raw, "References") {
		t.Error(raw)
	}
}

func TestReceipt(t *testing.T) {
	original := &model.Message{MessageSummary: model.MessageSummary{Subject: "Olá", MessageID: new("o@example.com")}}
	built := BuildReceipt(original, me, model.Address{Name: new("Bob"), Email: "bob@example.com"})
	checkRaw(t, built.Raw)
	raw := string(built.Raw)
	msg, _ := mailparse.Parse(built.Raw)
	if got := structure(msg.Part(0)); got != "report[plain disposition-notification]" {
		t.Errorf("structure %s", got)
	}
	if !strings.Contains(raw, `Content-Type: multipart/report; report-type="disposition-notification";`) ||
		!strings.Contains(raw, "\r\n\r\nReporting-UA: example.com; LowMail\r\nFinal-Recipient: rfc822;me@example.com\r\nOriginal-Message-ID: <o@example.com>\r\n"+
			"Disposition: manual-action/MDN-sent-manually; displayed\r\n") || !strings.Contains(raw, "\r\nTo: <bob@example.com>\r\n") {
		t.Error(raw)
	}
	if m := readBack(t, built.Raw); m.Subject != "Read: Olá" {
		t.Errorf("subject %q", m.Subject)
	}
	// A long id does not make it encoded: RFC 8098 allows only 7bit.
	original.MessageID = new(strings.Repeat("A", 120) + "@prod.outlook.example")
	raw = string(BuildReceipt(original, me, me).Raw)
	if !strings.Contains(raw, "Content-Type: message/disposition-notification\r\nContent-Transfer-Encoding: 7bit\r\n") ||
		!strings.Contains(raw, "\r\nOriginal-Message-ID: <"+*original.MessageID+">\r\n") {
		t.Error(raw)
	}
	original.MessageID = nil
	if raw := BuildReceipt(original, me, me).Raw; bytes.Contains(raw, []byte("Original-Message-ID")) {
		t.Errorf("%s", raw)
	}
}

func TestLargePastedImages(t *testing.T) {
	data := make([]byte, 1<<20)
	image := `<img src="data:image/png;base64,` + base64.StdEncoding.EncodeToString(data) + `">`
	raw := build(t, model.Draft{HTML: new(strings.Repeat(image, 8))})
	if n := strings.Count(raw, "Content-ID: <"); n != 8 {
		t.Errorf("%d images", n)
	}
	// An address without its end stays as it is.
	open := `<img src="data:image/png;base64,AAAA`
	if html, images := extractDataImages(strings.Repeat("<img src=", 3)+open, "x"); len(images) != 0 || !strings.HasSuffix(html, open) {
		t.Errorf("got %q", html)
	}
}

func FuzzBuild(f *testing.F) {
	f.Add("subject", "name", "a@example.com", "text", "<p>html</p>", "f.txt", "text/plain", []byte("data"))
	f.Add("=?utf-8?q?x?=", "\r\n", "é@é", "\r", `<img src="data:image/png;base64,AAAA">`, "\x00", "message/rfc822", []byte("\r\n\xff"))
	f.Fuzz(func(t *testing.T, subject, name, email, text, html, file, contentType string, data []byte) {
		if bytes.IndexByte(data, 0) >= 0 || bytes.ContainsFunc(data, func(c rune) bool { return c == utf8.RuneError }) || len(data) > 900 || len(email) > 200 {
			return // an attached message goes as it is
		}
		draft := &model.Draft{Subject: subject, To: []model.Address{{Name: &name, Email: email}, {Email: email}}, Text: text, HTML: &html, MessageID: &email, References: []string{name, email}}
		built, err := Build(draft, model.Address{Name: &name, Email: email}, []model.ResolvedAttachment{
			{Filename: file, ContentType: contentType, Bytes: data},
			{Filename: file, ContentType: contentType, Bytes: data, Inline: true, ContentID: &name},
		}, true, nil)
		if err != nil {
			t.Fatal(err)
		}
		if utf8.ValidString(subject + name + email + file + contentType) {
			checkRaw(t, built.Raw)
		}
		readBack(t, built.Raw)
		if names := fmt.Sprint(fieldNames(string(built.Raw))); strings.Count(names, "Subject") != 1 || strings.Contains(names, "Bcc") {
			t.Errorf("fields %s", names)
		}
	})
}
