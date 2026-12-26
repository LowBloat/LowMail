package compose

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
)

func identity(id, email string) model.Identity {
	return model.Identity{ID: id, Name: "Me", Email: email}
}

func readBack(t *testing.T, raw []byte) *model.Message {
	t.Helper()
	m, err := message.Parse(raw, "INBOX", 1, model.Flags{}, message.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func emails(list []model.Address) string {
	var out []string
	for _, a := range list {
		out = append(out, a.Email)
	}
	return strings.Join(out, " ")
}

func TestPrefixedSubject(t *testing.T) {
	for _, c := range [][3]string{
		{"RES: ENC: Re: Hello", "Re:", "Re: Hello"},
		{"Hello", "Fwd:", "Fwd: Hello"},
		{" rE:FW:  Aw: x ", "Re:", "Re: x"},
		{"Re", "Re:", "Re: Re"},
		{"", "Re:", "Re: "},
		{"Report: re: x", "Re:", "Re: Report: re: x"},
	} {
		if got := PrefixedSubject(c[0], c[1]); got != c[2] {
			t.Errorf("%q: got %q, want %q", c[0], got, c[2])
		}
	}
}

const plan = "From: Bob <bob@example.com>\r\nTo: me@example.com, carol@example.com\r\nCc: dave@example.com, Me <ME@example.com>\r\n" +
	"Subject: Plan\r\nMessage-ID: <m1@example.com>\r\nDate: Mon, 2 Mar 2026 10:00:00 +0000\r\n\r\nHello\r\n> before\r\n"

func TestReplyAll(t *testing.T) {
	d := Prepare(model.ComposeReplyAll, readBack(t, []byte(plan)), model.MessageRef{Folder: "INBOX", UID: 1},
		[]model.Identity{identity("i1", "me@example.com")}, DefaultQuoteStyle(), false)
	if emails(d.To) != "bob@example.com" || emails(d.Cc) != "carol@example.com dave@example.com" {
		t.Errorf("to %q, cc %q", emails(d.To), emails(d.Cc))
	}
	if d.Subject != "Re: Plan" || model.Str(d.InReplyTo) != "m1@example.com" || !slices.Equal(d.References, []string{"m1@example.com"}) {
		t.Errorf("%q %q %q", d.Subject, model.Str(d.InReplyTo), d.References)
	}
	if want := "\n\nEm 02/03/2026 10:00, Bob <bob@example.com> escreveu:\n> Hello\n>> before"; d.Text != want || d.HTML != nil {
		t.Errorf("text %q, want %q", d.Text, want)
	}
	if *d.Source != (model.MessageRef{Folder: "INBOX", UID: 1}) || *d.IdentityID != "i1" || d.From.Email != "me@example.com" {
		t.Errorf("%+v", d)
	}
}

func TestReplyAllToMany(t *testing.T) {
	var cc strings.Builder
	const n = 60_000 // comparing each with each would take minutes
	for i := range n {
		fmt.Fprintf(&cc, "User%d@x.example, USER%d@x.example, ", i, i/2)
	}
	d := Prepare(model.ComposeReplyAll, readBack(t, []byte("From: user1@x.example\r\nCc: "+cc.String()+"\r\n\r\nx")), model.MessageRef{}, nil, DefaultQuoteStyle(), false)
	if len(d.Cc) != n-1 || d.Cc[0].Email != "User0@x.example" || d.Cc[1].Email != "User2@x.example" {
		t.Errorf("%d in cc: %v", len(d.Cc), d.Cc[:min(3, len(d.Cc))])
	}
	if got := EnvelopeRecipients(&d); len(got) != n || got[0] != "user1@x.example" {
		t.Errorf("%d recipients", len(got))
	}
}

func TestQuoteText(t *testing.T) {
	for in, want := range map[string]string{
		"":                       "",
		"a\n":                    "> a",
		"a\r\n\r\n> b\n >c":      "> a\n> \n>> b\n>  >c",
		"a\rnot my words\r\nb\r": "> a\n> not my words\n> b",
	} {
		if got := quoteText(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestReplyRecipients(t *testing.T) {
	me := []model.Identity{identity("i1", "me@example.com")}
	reply := func(raw string) string {
		d := Prepare(model.ComposeReply, readBack(t, []byte(raw)), model.MessageRef{}, me, DefaultQuoteStyle(), true)
		return emails(d.To)
	}
	if got := reply("From: a@x.example\r\nReply-To: list@x.example\r\n\r\nx"); got != "list@x.example" {
		t.Errorf("with Reply-To: %q", got)
	}
	// Answering what one sent goes on with the same people.
	if got := reply("From: ME@example.com\r\nReply-To: list@x.example\r\nTo: b@x.example\r\n\r\nx"); got != "b@x.example" {
		t.Errorf("own message: %q", got)
	}
}

func TestQuotes(t *testing.T) {
	original := readBack(t, []byte("From: \"A <b>\" <a@example.com>\r\nTo: b@example.com\r\nCc: c@example.com\r\nSubject: 1 < 2\r\nMessage-ID: <m@x>\r\n"+
		"Date: Mon, 2 Mar 2026 23:30:00 +0000\r\nContent-Type: text/html\r\n\r\n<p>Hi</p>"))
	style := QuoteStyle{Locale: "en-US", TZOffsetMinutes: 60, ReplyOnTop: false}
	d := Prepare(model.ComposeReply, original, model.MessageRef{}, nil, style, true)
	if h := *d.HTML; !strings.HasPrefix(h, `<div class="lm-quote-header">On Mar 3, 2026, 00:30, `) || !strings.HasSuffix(h, "<p>Hi</p></blockquote><p><br></p>") || strings.Contains(h, "<b>") {
		t.Errorf("reply %q", h)
	}
	unnamed := []model.Identity{{ID: "i1", Name: " ", Email: "b@example.com"}}
	if d := Prepare(model.ComposeReply, original, model.MessageRef{}, unnamed, style, true); d.From == nil || d.From.Name != nil || d.From.Email != "b@example.com" {
		t.Errorf("an identity without a name: %+v", d.From)
	}
	if d.IdentityID != nil || d.From != nil {
		t.Errorf("an identity from nowhere: %+v", d.From)
	}
	d = Prepare(model.ComposeForward, original, model.MessageRef{}, nil, style, true)
	if h := *d.HTML; !strings.Contains(h, "<b>Subject:</b> 1 &lt; 2<br>") || !strings.Contains(h, "<b>Cc:</b> c@example.com<br><br></div><p>Hi</p>") || len(d.To) != 0 {
		t.Errorf("forward %q", h)
	}
	d = Prepare(model.ComposeForward, original, model.MessageRef{}, nil, DefaultQuoteStyle(), false)
	if !strings.HasPrefix(d.Text, "\n\n---------- Mensagem encaminhada ----------\nDe: ") || !strings.HasSuffix(d.Text, "Cc: c@example.com\n\nHi\n") {
		t.Errorf("forward %q", d.Text)
	}
	vietnamese := QuoteStyle{Locale: "vi", TZOffsetMinutes: 7 * 60, ReplyOnTop: true}
	d = Prepare(model.ComposeReply, original, model.MessageRef{}, nil, vietnamese, false)
	if !strings.HasPrefix(d.Text, "\n\nVào 03/03/2026 06:30, ") || !strings.Contains(d.Text, " đã viết:\n> Hi") {
		t.Errorf("reply %q", d.Text)
	}
	d = Prepare(model.ComposeForward, original, model.MessageRef{}, nil, vietnamese, false)
	if !strings.HasPrefix(d.Text, "\n\n---------- Thư được chuyển tiếp ----------\nTừ: ") || !strings.Contains(d.Text, "\nChủ đề: 1 < 2\n") {
		t.Errorf("forward %q", d.Text)
	}
	if d := Prepare(model.ComposeForwardAttachment, original, model.MessageRef{}, nil, style, false); d.HTML != nil || d.Text != "" || d.Subject != "Fwd: 1 < 2" {
		t.Errorf("as attachment: %+v", d)
	}
}

func TestQuoteStyleDefaults(t *testing.T) {
	var s QuoteStyle
	if err := json.Unmarshal([]byte(`{"tzOffsetMinutes":-180}`), &s); err != nil {
		t.Fatal(err)
	}
	if want := (QuoteStyle{Locale: "pt-BR", TZOffsetMinutes: -180, ReplyOnTop: true}); s != want {
		t.Errorf("got %+v, want %+v", s, want)
	}
	for _, offset := range []int32{-1 << 31, 1<<31 - 1, 1440} { // no such time zone
		s.TZOffsetMinutes = offset
		if got := s.formatDate(0); got != "01/01/1970 00:00" {
			t.Errorf("offset %d: %q", offset, got)
		}
	}
}

func TestPickIdentity(t *testing.T) {
	list := []model.Identity{identity("a", "a@example.com"), identity("b", "b@example.com"), identity("c", "c@example.com")}
	list[2].IsDefault = true
	for _, c := range []struct{ raw, want string }{
		{"From: x@example.com\r\nTo: y@example.com\r\nCc: B@Example.com\r\n\r\n", "b"},
		{"From: a@example.com\r\nTo: y@example.com\r\n\r\n", "a"},
		{"From: x@example.com\r\n\r\n", "c"},
	} {
		if got := PickIdentity(readBack(t, []byte(c.raw)), list); got.ID != c.want {
			t.Errorf("%q: %q", c.raw, got.ID)
		}
	}
	if got := PickIdentity(&model.Message{}, list[:2]); got != &list[0] {
		t.Errorf("without a default: %+v", got)
	}
	if got := PickIdentity(&model.Message{}, nil); got != nil {
		t.Errorf("without identities: %+v", got)
	}
}

// A saved draft opens again with everything that was in it.
func TestDraftComesBack(t *testing.T) {
	after := int64(86_400_000)
	draft := model.Draft{
		To:         []model.Address{{Name: new("Ana, a chefe"), Email: "ana@example.com"}},
		Cc:         []model.Address{{Email: "c@example.com"}},
		Bcc:        []model.Address{{Name: new("Zoë"), Email: "z@example.com"}},
		ReplyTo:    []model.Address{{Email: "r@example.com"}},
		Subject:    "Reunião às 10",
		HTML:       new("<p>Olá</p>"),
		InReplyTo:  new("p@example.com"),
		References: []string{"o@example.com", "p@example.com"},
		Priority:   model.PriorityLow,
		MessageID:  new("draft-1@example.com"),
	}
	meta := &DraftMeta{
		IdentityID: new("i2"),
		Source:     &model.MessageRef{Folder: "Relat&APM-rios", UID: 12},
		Mode:       model.ComposeReplyAll,
		HTML:       true,
		FollowUp:   &model.FollowUpAsk{AfterMs: &after},
		PGP:        model.DraftPGP{Sign: true},
	}
	from := model.Address{Name: new("Me"), Email: "me@example.com"}
	built, err := Build(&draft, from, nil, true, meta)
	if err != nil {
		t.Fatal(err)
	}
	identities := []model.Identity{identity("i1", "other@example.com")}
	got := Prepare(model.ComposeDraft, readBack(t, built.Raw), model.MessageRef{Folder: "Drafts", UID: 1}, identities, DefaultQuoteStyle(), true)
	want := draft
	want.Mode, want.IdentityID, want.Source, want.FollowUp, want.PGP, want.From = meta.Mode, meta.IdentityID, meta.Source, meta.FollowUp, meta.PGP, &from
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) {
		t.Errorf("got  %s\nwant %s", a, b)
	}

	// Text drafts stay text, and the sender's identity wins.
	meta.HTML = false
	draft.HTML, draft.Text = nil, "Olá\n"
	built, _ = Build(&draft, from, nil, true, meta)
	identities = append(identities, identity("i3", "me@example.com"))
	got = Prepare(model.ComposeDraft, readBack(t, built.Raw), model.MessageRef{}, identities, DefaultQuoteStyle(), true)
	if got.HTML != nil || strings.TrimSpace(got.Text) != "Olá" || *got.IdentityID != "i3" {
		t.Errorf("html %v, text %q, identity %q", got.HTML, got.Text, *got.IdentityID)
	}
}

func TestDraftMetaOf(t *testing.T) {
	header := func(value string) *model.Message {
		return &model.Message{Headers: [][2]string{{"Subject", "x"}, {"x-lowmail-DRAFT", value}}}
	}
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	if m := DraftMetaOf(header(encode(`{"identityId":"i","mode":"reply","later":1}`))); m == nil || *m.IdentityID != "i" || m.Mode != model.ComposeReply {
		t.Errorf("got %+v", m)
	}
	for _, bad := range []string{"", "!", encode("{"), encode(`{"mode":"nothing"}`), encode(`[]`)} {
		if m := DraftMetaOf(header(bad)); m != nil {
			t.Errorf("%q: got %+v", bad, m)
		}
	}
	if DraftMetaOf(&model.Message{}) != nil {
		t.Error("from no header")
	}
	// One too long for a line, which is folded.
	meta := DraftMeta{Source: &model.MessageRef{Folder: strings.Repeat("folder", 500), UID: 1}}
	built, err := Build(&model.Draft{}, model.Address{Email: "me@example.com"}, nil, true, &meta)
	if err != nil {
		t.Fatal(err)
	}
	checkRaw(t, built.Raw)
	if got := DraftMetaOf(readBack(t, built.Raw)); got == nil || *got.Source != *meta.Source {
		t.Errorf("got %+v", got)
	}
}

func TestEnvelopeRecipients(t *testing.T) {
	d := &model.Draft{
		To:  []model.Address{{Email: "a@x.example"}, {Email: "b@x.example"}},
		Cc:  []model.Address{{Email: "A@X.example"}},
		Bcc: []model.Address{{Email: "c@x.example"}},
	}
	if got := EnvelopeRecipients(d); !slices.Equal(got, []string{"a@x.example", "b@x.example", "c@x.example"}) {
		t.Errorf("got %q", got)
	}
}
