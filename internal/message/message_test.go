package message

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/sanitize"
	"github.com/LowBloat/LowMail/internal/trust"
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
	"--b1\r\n" +
	"Content-Type: multipart/related; boundary=\"b2\"\r\n" +
	"\r\n" +
	"--b2\r\n" +
	"Content-Type: text/html; charset=utf-8\r\n" +
	"\r\n" +
	"<p>Olá <img src=\"cid:logo@x\"><img src=\"https://tracker.example/p.gif\"></p>\r\n" +
	"--b2\r\n" +
	"Content-Type: image/png\r\n" +
	"Content-ID: <logo@x>\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"iVBORw0KGgo=\r\n" +
	"--b2--\r\n" +
	"--b1\r\n" +
	"Content-Type: application/pdf; name=\"relatório.pdf\"\r\n" +
	"Content-Disposition: attachment; filename=\"relatório.pdf\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"JVBERi0xLjQK\r\n" +
	"--b1--\r\n"

func parse(t *testing.T, raw string) *model.Message {
	t.Helper()
	m, err := Parse([]byte(raw), "INBOX", 7, model.Flags{Seen: true}, ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestParse(t *testing.T) {
	m := parse(t, sample)
	if m.Subject != "Relatório mensal" || model.Str(m.From[0].Name) != "João Silva" || len(m.To) != 2 || m.Priority != model.PriorityHigh {
		t.Errorf("summary %+v", m.MessageSummary)
	}
	if m.UID != 7 || m.Folder != "INBOX" || int(m.Size) != len(sample) || !m.Flags.Seen || !m.HasAttachments || !m.RemoteContent {
		t.Errorf("summary %+v", m.MessageSummary)
	}
	if !strings.Contains(*m.HTML, "data:image/png;base64,iVBORw0KGgo=") || strings.Contains(*m.HTML, "tracker.example") {
		t.Errorf("HTML %s", *m.HTML)
	}
	if len(m.Attachments) != 2 || !m.Attachments[0].Inline || *m.Attachments[0].ContentID != "logo@x" || m.Attachments[1].Inline {
		t.Fatalf("attachments %+v", m.Attachments)
	}
	file := m.Attachments[1]
	if file.Filename != "relatório.pdf" || file.ContentType != "application/pdf" || file.Size != 9 || file.ContentID != nil {
		t.Errorf("file %+v", file)
	}
	if m.ReceiptTo == nil || m.ReceiptTo.Email != "joao@example.com" {
		t.Errorf("receipt to %+v", m.ReceiptTo)
	}
	if m.Headers[2] != [2]string{"Subject", "Relatório mensal"} || len(m.Headers) != 8 {
		t.Errorf("headers %q", m.Headers)
	}
	if m.UnsubscribeInfo != nil || m.UnsubscribePost || m.PGP != nil || len(m.Invites) != 0 {
		t.Errorf("more than there is: %+v", m)
	}
	got, err := ExtractPart([]byte(sample), file.Part)
	if err != nil || got.Name != "relatório.pdf" || got.ContentType != "application/pdf" || string(got.Data) != "%PDF-1.4\n" {
		t.Errorf("part %+v, %v", got, err)
	}

	m, _ = Parse([]byte(sample), "INBOX", 7, model.Flags{}, ReadOptions{AllowRemote: true})
	if !strings.Contains(*m.HTML, "https://tracker.example/p.gif") {
		t.Errorf("allowed, but no remote image: %s", *m.HTML)
	}
}

func TestUnsubscribeHeaders(t *testing.T) {
	const post = "List-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n"
	const raw = "From: News <news@shop.example>\r\nTo: ana@example.com\r\nSubject: Ofertas\r\nList-Id: Shop News <news.shop.example>\r\n" +
		"List-Unsubscribe: <mailto:leave@shop.example?subject=stop>,\r\n <https://shop.example/u/abc>\r\n" + post + "Content-Type: text/plain\r\n\r\nOi\r\n"
	m := parse(t, raw)
	info := m.UnsubscribeInfo
	if !m.UnsubscribePost || info == nil || info.Method != model.UnsubscribeOneClick || info.Target != "shop.example" || info.List != "list:news.shop.example" || info.URL != nil {
		t.Errorf("post %v, info %+v", m.UnsubscribePost, info)
	}
	// Without the Post header the e-mail is sent instead.
	m = parse(t, strings.Replace(raw, post, "", 1))
	info = m.UnsubscribeInfo
	if m.UnsubscribePost || info == nil || info.Method != model.UnsubscribeMail || info.Target != "leave@shop.example" {
		t.Errorf("post %v, info %+v", m.UnsubscribePost, info)
	}
}

func TestBodies(t *testing.T) {
	for _, c := range []struct{ name, raw, html, text string }{
		{"text", "Subject: x\r\n\r\na < b\r\n", "a &lt; b", "a < b\r\n"},
		{"HTML", "Content-Type: text/html\r\n\r\n<p>Hi <b>you</b></p><script>x</script>", "<p>Hi <b>you</b></p>", "Hi **you**\n"},
		{"empty HTML", "Content-Type: text/html\r\n\r\n \r\n", "", ""},
		{"an image alone", "Content-Type: image/png\r\nContent-Transfer-Encoding: base64\r\n\r\nAAAA\r\n", `<p><img src="data:image/png;base64,AAAA" style="max-width:100%"></p>`, ""},
	} {
		m := parse(t, c.raw)
		if model.Str(m.Text) != c.text || (m.Text == nil) != (c.text == "") {
			t.Errorf("%s: text %q, want %q", c.name, model.Str(m.Text), c.text)
		}
		if !strings.Contains(model.Str(m.HTML), c.html) || (m.HTML == nil) != (c.html == "") {
			t.Errorf("%s: HTML %q, want %q", c.name, model.Str(m.HTML), c.html)
		}
	}
}

func related(html, imageHeader string, image []byte) string {
	return "Content-Type: multipart/related; boundary=b\r\n\r\n--b\r\nContent-Type: text/html\r\n\r\n" + html + "\r\n--b\r\n" + imageHeader +
		"Content-Transfer-Encoding: base64\r\n\r\n" + base64.StdEncoding.EncodeToString(image) + "\r\n--b--\r\n"
}

func TestInlineImages(t *testing.T) {
	m := parse(t, related(`<img src="cid:a@x"><img src="cid:a@x"><img src="cid:other">`, "Content-Type: image/png\r\nContent-ID: <a@x>\r\n", []byte("abc")))
	if n := strings.Count(*m.HTML, "data:image/png;base64,YWJj"); n != 2 {
		t.Errorf("%d images in %s", n, *m.HTML)
	}
	if !m.Attachments[0].Inline || m.HasAttachments {
		t.Errorf("attachments %+v", m.Attachments)
	}

	// Large images, types that would end the address, and other files stay out.
	for _, c := range []struct {
		header string
		image  []byte
	}{
		{"Content-Type: image/png\r\nContent-ID: <a@x>\r\n", make([]byte, maxInlineImage+1)},
		{"Content-Type: image/x\"onload=y\r\nContent-ID: <a@x>\r\n", []byte("abc")},
		{"Content-Type: text/html\r\nContent-ID: <a@x>\r\n", []byte("<script>")},
	} {
		m := parse(t, related(`<p>x</p><img src="cid:a@x">`, c.header, c.image))
		if len(*m.HTML) > 2000 || strings.Contains(*m.HTML, "onload") || strings.Contains(*m.HTML, "data:text") {
			t.Errorf("%q: %.300s", c.header, *m.HTML)
		}
	}
}

// What a phone sends in the middle of the text can be opened and saved, and
// goes along when the message is forwarded.
func TestMediaInTheText(t *testing.T) {
	media := func(contentType, more string) string {
		return "--b\r\nContent-Type: " + contentType + "\r\nContent-Disposition: inline; filename=IMG_1\r\n" + more + "Content-Transfer-Encoding: base64\r\n\r\nYWJj\r\n"
	}
	const text = "--b\r\nContent-Type: text/plain\r\n\r\nHi\r\n"
	head := func(kind string) string { return "Content-Type: multipart/" + kind + "; boundary=b\r\n\r\n" }
	for name, c := range map[string]struct {
		raw    string
		files  int
		inline int
		images int
	}{
		"photo":            {head("mixed") + text + media("image/jpeg", "") + text + "--b--\r\n", 0, 0, 1},
		"film":             {head("mixed") + text + media("video/quicktime", "") + text + "--b--\r\n", 1, 0, 0},
		"sound and a file": {head("mixed") + text + media("audio/x-m4a", "") + media("application/pdf", "") + "--b--\r\n", 2, 0, 0},
		"new photo format": {head("mixed") + text + media("image/heic", "") + "--b--\r\n", 1, 0, 1},
		"in the HTML": {head("related") + "--b\r\nContent-Type: text/html\r\n\r\n<img src=cid:a><img src=cid:h>\r\n" +
			media("image/png", "Content-ID: <a>\r\n") + media("image/heic", "Content-ID: <h>\r\n") + "--b--\r\n", 1, 1, 2},
		"nothing else": {"Content-Type: video/mp4\r\nContent-Transfer-Encoding: base64\r\n\r\nYWJj", 1, 0, 0},
	} {
		m := parse(t, c.raw)
		files, inline := 0, 0
		last := -1
		for _, a := range m.Attachments {
			if a.Inline {
				inline++
			} else {
				files++
			}
			id, _ := strconv.Atoi(a.Part)
			if id <= last {
				t.Errorf("%s: %+v out of order", name, m.Attachments)
			}
			last = id
			if f, err := ExtractPart([]byte(c.raw), a.Part); err != nil || string(f.Data) != "abc" || f.Name != a.Filename {
				t.Errorf("%s: %+v, %v", name, f, err)
			}
		}
		if files != c.files || inline != c.inline || m.HasAttachments != (files > 0) {
			t.Errorf("%s: %+v", name, m.Attachments)
		}
		if images := strings.Count(model.Str(m.HTML), "data:image/"); images != c.images {
			t.Errorf("%s: %d images", name, images)
		}
	}
}

// A small message cannot become a huge page.
func TestRepeatedImage(t *testing.T) {
	image := make([]byte, 4<<20)
	m := parse(t, related(strings.Repeat(`<img src="cid:a@x">`, 5000), "Content-Type: image/png\r\nContent-ID: <a@x>\r\n", image))
	if len(*m.HTML) > 2*(maxRepeats+len(image)) {
		t.Errorf("%d bytes of HTML", len(*m.HTML))
	}
	if n := strings.Count(*m.HTML, "<img"); n != 5000 {
		t.Errorf("%d images", n)
	}
	if n := strings.Count(*m.HTML, sanitize.BlockedImage[strings.IndexByte(sanitize.BlockedImage, ',')+1:]); n != 5000-1-maxRepeats/len(image) {
		t.Errorf("%d blank images", n)
	}
}

func TestHugeText(t *testing.T) {
	m := parse(t, "Subject: x\r\n\r\n"+strings.Repeat("é", maxBody))
	if len(*m.Text) > maxBody+1 || strings.Contains(*m.Text, "\ufffd") {
		t.Errorf("%d bytes of text", len(*m.Text))
	}
	// Text that becomes far more HTML than it is long.
	for _, s := range []string{">", ">>>>>>>>>>a\nb\n", "a@b.co "} {
		m := parse(t, "Subject: x\r\n\r\n"+strings.Repeat(s, maxBody/len(s)))
		if len(*m.HTML) > 2*maxBody || len(*m.Text) < maxBody/100 {
			t.Errorf("%q: %d bytes of HTML, %d of text", s, len(*m.HTML), len(*m.Text))
		}
	}
	// An image written into the HTML does not use the text up.
	image := base64.StdEncoding.EncodeToString(make([]byte, maxBody))
	m = parse(t, "Content-Type: text/html\r\n\r\n<img src=\"data:image/png;base64,"+image+"\"><p>after</p>")
	if !strings.Contains(*m.HTML, image) || !strings.Contains(*m.HTML, "<p>after</p>") || model.Str(m.Text) != "after\n" {
		t.Errorf("%d bytes of HTML, text %q", len(*m.HTML), model.Str(m.Text))
	}
}

func TestShowText(t *testing.T) {
	text, html := ShowText("Hi <b>Ana</b>\n> https://example.com/", false)
	if model.Str(text) != "Hi <b>Ana</b>\n> https://example.com/" {
		t.Errorf("text %q", model.Str(text))
	}
	if m := parse(t, "Subject: x\r\n\r\n"+*text); model.Str(html) != model.Str(m.HTML) {
		t.Errorf("HTML %q, in a message %q", model.Str(html), model.Str(m.HTML))
	}
	if text, html := ShowText(" \n", false); text != nil || html != nil {
		t.Error("blanks are something to see")
	}
	text, html = ShowText(strings.Repeat(">", maxBody), false)
	if len(*text) >= maxBody/10 || len(*html) > 2*maxBody {
		t.Errorf("%d bytes of HTML for %d of text", len(*html), len(*text))
	}
}

func TestCut(t *testing.T) {
	for _, c := range []struct {
		text string
		html bool
		left int
		want string
		rest int
	}{
		{"", false, 0, "", 0},
		{"abc", false, 3, "abc", 0},
		{"abc", false, 2, "ab", 0},
		{"aé", false, 2, "a", 0},
		{"a>b", false, 42, "a>b", 0},
		{"a>b", false, 41, "a>", 0},
		{"a>b", false, 40, "a", 0},
		{"a>b", true, 3, "a>b", 0},
		{"a:b", false, 9, "a:b", 6},
		{"a://b", false, 9, "a", 0},
		{`;base64,AAAA+/=="b`, true, 12, `;base64,AAAA+/=="b`, 2},
		{`;base64,AAAA+/=="b`, true, 9, `;base64,AAAA+/=="`, 0},
		{`;base64,AAAA`, true, 7, "", 0},
		{`;base64,AAAA`, false, 9, ";base64,A", 0},
	} {
		left := c.left
		if got := cut(c.text, c.html, &left); got != c.want || left != c.rest {
			t.Errorf("%q, %d: %q and %d, want %q and %d", c.text, c.left, got, left, c.want, c.rest)
		}
	}
}

func TestFileNames(t *testing.T) {
	for _, c := range []struct{ header, want string }{
		{"Content-Type: application/pdf\r\n", "attachment-1.pdf"},
		{"Content-Type: application/x-thing\r\n", "attachment-1.bin"},
		{"Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"../a/b.pdf\"\r\n", ".._a_b.pdf"},
		{"Content-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"  \"\r\n", "attachment-1.pdf"},
		{"Content-Type: application/pdf; name=n.pdf\r\n", "n.pdf"},
		// Shown as "invoice_exe.pdf" by whatever obeys U+202E.
		{"Content-Disposition: attachment; filename*=utf-8''invoice_%E2%80%AEfdp.exe\r\n", "invoice_fdp.exe"},
		{"Content-Type: application/pdf; name=\"=?utf-8?q?invoice=5F=E2=80=AEfdp.exe?=\"\r\n", "invoice_fdp.exe"},
		{"Content-Type: message/rfc822\r\n\r\nSubject: a/b: \"c\"?\r\n", "a_b_ _c__.eml"},
		{"Content-Type: message/rfc822\r\n\r\nFrom: x@y\r\n", "message.eml"},
		{"Content-Type: message/rfc822\r\n\r\nSubject: \r\nFrom: x@y\r\n", "message.eml"},
	} {
		raw := "Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\ntext\r\n--b\r\n" + c.header + "\r\nx\r\n--b--\r\n"
		m := parse(t, raw)
		if len(m.Attachments) != 1 || m.Attachments[0].Filename != c.want {
			t.Errorf("%q: %+v, want %q", c.header, m.Attachments, c.want)
			continue
		}
		if f, err := ExtractPart([]byte(raw), m.Attachments[0].Part); err != nil || f.Name != c.want {
			t.Errorf("%q: part %+v, %v", c.header, f, err)
		}
	}
}

func TestExtractPart(t *testing.T) {
	inner := "Subject: Inner\r\n\r\nBody é\r\n"
	raw := []byte("Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: message/rfc822\r\n\r\n" + inner + "\r\n--b--\r\n")
	m := parse(t, string(raw))
	f, err := ExtractPart(raw, m.Attachments[0].Part)
	if err != nil || string(f.Data) != inner || f.Name != "Inner.eml" || f.ContentType != "message/rfc822" {
		t.Errorf("got %+v, %v", f, err)
	}
	for id, want := range map[string]*apperr.Error{
		"":            apperr.NewInvalid("Invalid attachment."),
		"-1":          apperr.NewInvalid("Invalid attachment."),
		"1.2":         apperr.NewInvalid("Invalid attachment."),
		"99999999999": apperr.NewInvalid("Invalid attachment."),
		"99":          apperr.NewNotFound("The attachment no longer exists."),
		"4294967295":  apperr.NewNotFound("The attachment no longer exists."),
	} {
		_, err := ExtractPart(raw, id)
		var got *apperr.Error
		if !errors.As(err, &got) || got.Kind != want.Kind || got.Message != want.Message {
			t.Errorf("%q: %v, want %v", id, err, want)
		}
	}
	if _, err := ExtractPart(nil, "0"); err == nil || err.Error() != "The message could not be read." {
		t.Errorf("no message: %v", err)
	}
	if _, err := Parse(nil, "INBOX", 1, model.Flags{}, ReadOptions{}); err == nil || err.Error() != "The message could not be read." {
		t.Errorf("no message: %v", err)
	}
}

func TestTrustAndInvites(t *testing.T) {
	raw := "From: PayPal <service@paypa1.example>\r\nReply-To: other@evil.example\r\n" +
		"Authentication-Results: mx.example.com;\r\n\tspf=pass smtp.mailfrom=paypa1.example;\r\n\tdkim=fail header.d=paypa1.example;\r\n\tdmarc=fail header.from=paypa1.example\r\n" +
		"Content-Type: multipart/alternative; boundary=b\r\n\r\n--b\r\nContent-Type: text/html\r\n\r\n" +
		`<a href="https://evil.example/">https://paypal.com/</a><img src="https://t.example/p.gif" width="1" height="1">` + "\r\n" +
		"--b\r\nContent-Type: text/calendar; method=REQUEST\r\n\r\nBEGIN:VCALENDAR\r\nMETHOD:REQUEST\r\nBEGIN:VEVENT\r\nUID:u1\r\nDTSTART:20261210T100000Z\r\n" +
		"SUMMARY:Lunch\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n--b--\r\n"
	m, err := Parse([]byte(raw), "INBOX", 1, model.Flags{}, ReadOptions{Trust: trust.Context{AccountDomains: []string{"example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	if m.Trust.Trackers != 1 || m.Trust.BlockedImages != 1 || m.Trust.LinkMismatches != 1 {
		t.Errorf("trust %+v", m.Trust)
	}
	b, _ := json.Marshal(m.Trust)
	if !strings.Contains(string(b), "evil.example") || !strings.Contains(string(b), "fail") {
		t.Errorf("neither Reply-To nor authentication in %s", b)
	}
	if len(m.Invites) != 1 {
		t.Errorf("invites %+v", m.Invites)
	}
}

// Broken messages: no crash, and always an answer the interface can read.
func TestBrokenMessages(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	bits := []string{"\r\n", "\r\n\r\n", "--b1", "--b2--", "\xff\xfe", "\x00", "=?utf-8?b?//79?=", "Content-Type: ", "message/rfc822", "image/\xff", "Content-ID: <\xff>\r\n",
		"; name=\"\xe9\"", "Subject: \xe9\r\n", "text/html", "<img src=cid:\xff>", "charset=utf-7", "boundary=", "\"", "From: \xc3 <\xff@\xfe>\r\n", "List-Unsubscribe: <https://\xff/>\r\n"}
	for i := range 3000 {
		raw := []byte(sample)
		for range 1 + r.IntN(8) {
			at := r.IntN(len(raw))
			switch r.IntN(3) {
			case 0:
				raw[at] = byte(r.IntN(256))
			case 1:
				raw = append(raw[:at:at], raw[min(at+r.IntN(60), len(raw)):]...)
			case 2:
				raw = append(raw[:at:at], append([]byte(bits[r.IntN(len(bits))]), raw[at:]...)...)
			}
			if len(raw) == 0 {
				raw = []byte("x")
			}
		}
		check(t, raw)
		if t.Failed() {
			t.Fatalf("message %d", i)
		}
	}
}

func check(t *testing.T, raw []byte) {
	t.Helper()
	before := bytes.Clone(raw)
	m, err := Parse(raw, "INBOX", 1, model.Flags{}, ReadOptions{})
	if err != nil {
		return
	}
	if _, err := json.Marshal(m); err != nil {
		t.Errorf("%v for %q", err, raw)
	}
	for _, a := range m.Attachments {
		f, err := ExtractPart(raw, a.Part)
		if err != nil || f.Name != a.Filename || f.ContentType != a.ContentType || uint64(len(f.Data)) != a.Size {
			t.Errorf("part %+v is %v, %v", a, f, err)
		}
	}
	if !bytes.Equal(raw, before) {
		t.Errorf("changed the message %q", before)
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: message/rfc822\n\nSubject: \xff\n\n--b\n"))
	f.Fuzz(func(t *testing.T, raw []byte) { check(t, raw) })
}

func BenchmarkParse(b *testing.B) {
	for _, size := range []int{1 << 10, 1 << 20, 8 << 20} {
		raw := []byte(related(`<p>x</p><img src="cid:a@x">`, "Content-Type: image/png\r\nContent-ID: <a@x>\r\n", make([]byte, size)))
		b.Run(strconv.Itoa(size>>10)+"k", func(b *testing.B) {
			b.SetBytes(int64(len(raw)))
			for b.Loop() {
				if _, err := Parse(raw, "", 1, model.Flags{}, ReadOptions{}); err != nil {
					b.Fatal(fmt.Sprint(err))
				}
			}
		})
	}
}
