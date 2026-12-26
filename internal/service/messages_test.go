package service

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/testserver"
)

// eitherCopy runs a test for an account without a local copy and for one that
// has it.
func eitherCopy(t *testing.T, test func(t *testing.T, change func(*Options))) {
	t.Run("without a copy", func(t *testing.T) { test(t, func(*Options) {}) })
	t.Run("with one", func(t *testing.T) { test(t, withCopy("")) })
}

func TestMessages(t *testing.T) {
	eitherCopy(t, func(t *testing.T, change func(*Options)) {
		c, _ := signIn(t, change)
		ctx := t.Context()
		page := mailPage(t, c, "INBOX", maxPage)
		var remote, inline, pdf bool
		// Twice: the second time from memory, or the copy.
		for range 2 {
			for _, uid := range page.UIDs {
				m := must(c.message(ctx, "INBOX", uid, reading{}))(t)
				if m.UID != uid || m.Folder != "INBOX" {
					t.Fatalf("message %d of %s", m.UID, m.Folder)
				}
				if encrypted := m.PGP != nil && m.PGP.Encrypted; m.HTML == nil && m.Text == nil && !encrypted {
					t.Errorf("%q has no body", m.Subject)
				}
				html := model.Str(m.HTML)
				if strings.Contains(strings.ToLower(html), "<script") {
					t.Errorf("%q runs a script", m.Subject)
				}
				if m.RemoteContent {
					remote = true
					if strings.Contains(html, `src="https://`) {
						t.Errorf("%q loads images from outside", m.Subject)
					}
					allowed := must(c.message(ctx, "INBOX", uid, reading{allowRemote: true}))(t)
					if !strings.Contains(model.Str(allowed.HTML), "https://") {
						t.Errorf("%q has no images", m.Subject)
					}
				}
				for _, a := range m.Attachments {
					if a.Inline {
						inline = inline || strings.Contains(html, "data:image/")
						continue
					}
					file := must(c.attachment(ctx, "INBOX", uid, a.Part))(t)
					if file.Name != a.Filename || uint64(len(file.Data)) != a.Size {
						t.Errorf("%q: %q has %d bytes, not %q with %d", m.Subject, file.Name, len(file.Data), a.Filename, a.Size)
					}
					pdf = pdf || file.ContentType == "application/pdf" && bytes.HasPrefix(file.Data, []byte("%PDF"))
				}
			}
		}
		if !remote || !inline || !pdf {
			t.Errorf("remote images %v, inline images %v, a PDF %v", remote, inline, pdf)
		}
		wantError(t, errorOf(c.message(ctx, "INBOX", 4_000_000_000, reading{})), apperr.NotFound, "The message no longer exists.")
	})
}

func TestFlags(t *testing.T) {
	eitherCopy(t, func(t *testing.T, change func(*Options)) {
		c, server := signIn(t, change)
		ctx := t.Context()
		uid := server.Deliver(alice, "INBOX", []byte("From: a@example.com\r\nSubject: x\r\n\r\nx\r\n"))
		mailPage(t, c, "INBOX", 5)
		flags := func() model.Flags {
			t.Helper()
			return must(c.summaries(ctx, "INBOX", []uint32{uid}))(t)[0].Flags
		}
		if m := must(c.message(ctx, "INBOX", uid, reading{}))(t); m.Flags.Seen || flags().Seen {
			t.Error("looking at it marked it as read")
		}
		if m := must(c.message(ctx, "INBOX", uid, reading{markSeen: true}))(t); !m.Flags.Seen || !flags().Seen {
			t.Error("opening it did not mark it as read")
		}
		if err := c.setFlags(ctx, "INBOX", []uint32{uid}, flagChange{Seen: new(false), Flagged: new(true), Forwarded: new(true)}); err != nil {
			t.Fatal(err)
		}
		if f := flags(); f.Seen || !f.Flagged || !f.Forwarded || f.Answered {
			t.Errorf("flags %+v", f)
		}
		// Neither of these asks the server.
		if err := c.setFlags(ctx, "Nowhere", nil, flagChange{Seen: new(true)}); err != nil {
			t.Error(err)
		}
		if err := c.setFlags(ctx, "Nowhere", []uint32{1}, flagChange{}); err != nil {
			t.Error(err)
		}
	})
}

// A message kept in memory that somebody else deleted.
func TestMessageGone(t *testing.T) {
	server := startServer(t)
	c, other := open(t, options(t, server, alice, withCopy(""))), open(t, options(t, server, alice))
	uid := mailPage(t, c, "INBOX", 5).UIDs[0]
	must(c.message(t.Context(), "INBOX", uid, reading{}))(t)
	if _, err := other.deleteMessages(t.Context(), "INBOX", []uint32{uid}, true); err != nil {
		t.Fatal(err)
	}
	wantError(t, errorOf(c.message(t.Context(), "INBOX", uid, reading{})), apperr.NotFound, "The message no longer exists. It may have been moved or deleted.")
	if page := c.listCached(mailQuery("INBOX", 5), false); slices.Contains(page.UIDs, uid) {
		t.Error("the copy still has it")
	}
}

// With the server gone, what was read is still there, unread mail stays
// unread, and a message stands alone.
func TestReadingOffline(t *testing.T) {
	c, server := signIn(t, withCopy(""))
	ctx := t.Context()
	page := mailPage(t, c, "INBOX", maxPage)
	i := slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return !m.Flags.Seen && len(m.References) > 0 })
	if i < 0 {
		i = slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return !m.Flags.Seen })
	}
	uid := page.UIDs[i]
	must(c.message(ctx, "INBOX", uid, reading{}))(t)
	unopened := page.UIDs[(i+1)%len(page.UIDs)]
	server.Shutdown()
	m := must(c.message(ctx, "INBOX", uid, reading{markSeen: true}))(t)
	if m.Flags.Seen || m.Subject != page.Items[i].Subject {
		t.Errorf("%q, seen %v", m.Subject, m.Flags.Seen)
	}
	if alone := must(c.conversation(ctx, "INBOX", uid))(t); alone != nil {
		t.Errorf("%d in the conversation", len(alone))
	}
	wantError(t, errorOf(c.message(ctx, "INBOX", unopened, reading{})), apperr.Network, "")
	wantError(t, c.setFlags(ctx, "INBOX", []uint32{uid}, flagChange{Seen: new(true)}), apperr.Network, "")
}

func TestMoveDeleteArchiveJunk(t *testing.T) {
	eitherCopy(t, func(t *testing.T, change func(*Options)) {
		c, _ := signIn(t, change)
		ctx := t.Context()
		events, stop := c.Subscribe()
		defer stop()
		total := func(folder string) uint32 { t.Helper(); return mailPage(t, c, folder, 1).Total }
		page := mailPage(t, c, "INBOX", 10)
		uids, before := page.UIDs, page.Total

		to := must(c.moveMessages(ctx, "INBOX", uids[:1], "Projetos/Clientes"))(t)
		if to.Folder != "Projetos/Clientes" || len(to.UIDs) != 1 {
			t.Errorf("moved to %+v", to)
		}
		waitEvent(t, events, func(e model.EventFolderChanged) bool { return e.Folder == to.Folder })
		if m := must(c.message(ctx, to.Folder, to.UIDs[0], reading{}))(t); m.Subject != page.Items[0].Subject {
			t.Errorf("%q is there", m.Subject)
		}
		deleted := must(c.deleteMessages(ctx, "INBOX", uids[1:2], false))(t)
		if deleted == nil || deleted.Folder != "Trash" {
			t.Errorf("deleted to %+v", deleted)
		}
		if to := must(c.archive(ctx, "INBOX", uids[2:3]))(t); to.Folder != "Archive" {
			t.Errorf("archived to %+v", to)
		}
		junk := must(c.junk(ctx, "INBOX", uids[3:4], true))(t)
		if f := must(c.summaries(ctx, junk.Folder, junk.UIDs))(t)[0].Flags; junk.Folder != "Junk" || !f.Junk {
			t.Errorf("junk in %+v, marked %v", junk, f.Junk)
		}
		if got := total("INBOX"); got != before-4 {
			t.Errorf("%d in the inbox, then %d", before, got)
		}
		back := must(c.junk(ctx, "Junk", junk.UIDs, false))(t)
		if f := must(c.summaries(ctx, "INBOX", back.UIDs))(t)[0].Flags; back.Folder != "INBOX" || f.Junk {
			t.Errorf("not junk in %+v, marked %v", back, f.Junk)
		}

		// From the trash it is for good.
		trash := mailPage(t, c, "Trash", 100)
		if gone := must(c.deleteMessages(ctx, "Trash", trash.UIDs, false))(t); gone != nil || total("Trash") != 0 {
			t.Errorf("deleted to %+v, %d left", gone, total("Trash"))
		}
		if gone := must(c.deleteMessages(ctx, "INBOX", uids[4:5], true))(t); gone != nil || total("Trash") != 0 || total("INBOX") != before-4 {
			t.Errorf("deleted to %+v; %d in the trash, %d in the inbox", gone, total("Trash"), total("INBOX"))
		}

		// Undo.
		before = total("INBOX")
		undo := must(c.deleteMessages(ctx, "INBOX", uids[5:7], false))(t)
		if len(undo.UIDs) != 2 {
			t.Fatalf("moved to %+v", undo)
		}
		must(c.moveMessages(ctx, undo.Folder, undo.UIDs, "INBOX"))(t)
		if got := total("INBOX"); got != before {
			t.Errorf("%d in the inbox, %d after the undo", before, got)
		}

		copied := must(c.copyMessages(ctx, "INBOX", uids[7:8], "Archive"))(t)
		if len(copied.UIDs) != 1 || total("INBOX") != before {
			t.Errorf("copied to %+v, %d left", copied, total("INBOX"))
		}
		// Nothing to do.
		for _, uids := range [][]uint32{nil, uids[7:8]} {
			if to := must(c.moveMessages(ctx, "INBOX", uids, "INBOX"))(t); to.Folder != "INBOX" || len(to.UIDs) != 0 {
				t.Errorf("moved to %+v", to)
			}
		}
		wantError(t, errorOf(c.moveMessages(ctx, "INBOX", uids[7:8], "Nowhere")), apperr.Server, "")
	})
}

// Servers that keep no keywords still move junk.
func TestJunkWithoutKeywords(t *testing.T) {
	c, server := signIn(t)
	server.LockKeywords(true)
	uids := mailPage(t, c, "INBOX", 1).UIDs[:1]
	if to := must(c.junk(t.Context(), "INBOX", uids, true))(t); to.Folder != "Junk" || len(to.UIDs) != 1 {
		t.Errorf("moved to %+v", to)
	}
}

func TestConversation(t *testing.T) {
	c, server := signIn(t)
	ctx := t.Context()
	page := mailPage(t, c, "INBOX", maxPage)
	i := slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return m.Subject == "Re: Migração do servidor de e-mail" })
	if i < 0 {
		t.Fatal("the demo has no conversation")
	}
	thread := must(c.conversation(ctx, "INBOX", page.UIDs[i]))(t)
	folders := map[string]bool{}
	ids := map[string]bool{}
	for _, m := range thread {
		folders[m.Folder] = true
		if ids[model.Str(m.MessageID)] {
			t.Errorf("%s twice", *m.MessageID)
		}
		ids[model.Str(m.MessageID)] = true
	}
	if len(thread) < 4 || !folders["INBOX"] || !folders["Sent"] {
		t.Errorf("%d messages in %v", len(thread), folders)
	}
	if !slices.IsSortedFunc(thread, func(a, b model.MessageSummary) int { return cmp.Compare(a.Date, b.Date) }) {
		t.Error("not the oldest first")
	}
	for _, header := range []string{"Message-ID: <alone@example.com>\r\n", ""} {
		uid := server.Deliver(alice, "INBOX", []byte("From: a@example.com\r\nSubject: alone\r\n"+header+"\r\nx\r\n"))
		if alone := must(c.conversation(ctx, "INBOX", uid))(t); alone != nil {
			t.Errorf("%d in the conversation", len(alone))
		}
	}
}

func TestImagePreviews(t *testing.T) {
	c, server := signIn(t)
	ctx := t.Context()
	previewed := false
	for _, s := range mailPage(t, c, "INBOX", maxPage).Items {
		if !s.HasAttachments {
			continue
		}
		for _, a := range must(c.message(ctx, "INBOX", s.UID, reading{}))(t).Attachments {
			url, err := c.attachmentData(ctx, "INBOX", s.UID, a.Part)
			if strings.HasPrefix(a.ContentType, "image/") && a.ContentType != "image/svg+xml" {
				if err != nil || !strings.HasPrefix(url, "data:"+a.ContentType+";base64,") {
					t.Errorf("%q: %.40q, %v", a.Filename, url, err)
				}
				previewed = true
			} else {
				wantError(t, err, apperr.Invalid, "Only images have a preview.")
			}
		}
	}
	if !previewed {
		t.Error("the demo has no images")
	}

	image := func(contentType string, size int) uint32 {
		return server.Deliver(alice, "INBOX", fmt.Appendf(nil,
			"From: a@example.com\r\nSubject: image\r\nContent-Type: %s; name=x\r\nContent-Disposition: attachment; filename=x\r\nContent-Transfer-Encoding: binary\r\n\r\n%s",
			contentType, strings.Repeat("a", size)))
	}
	part := must(c.message(ctx, "INBOX", image("image/svg+xml", 5), reading{}))(t).Attachments[0].Part
	wantError(t, errorOf(c.attachmentData(ctx, "INBOX", image("image/svg+xml", 5), part)), apperr.Invalid, "Only images")
	wantError(t, errorOf(c.attachmentData(ctx, "INBOX", image("image/png", maxPreview+1), part)), apperr.TooLarge, "The image is too large for a preview.")
	if url := must(c.attachmentData(ctx, "INBOX", image("image/png", 3), part))(t); url != "data:image/png;base64,YWFh" {
		t.Errorf("%q", url)
	}
}

func TestTrustSignals(t *testing.T) {
	c, server := signIn(t)
	ctx := t.Context()
	page := mailPage(t, c, "INBOX", maxPage)
	uidOf := func(id string) uint32 {
		t.Helper()
		i := slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return model.Str(m.MessageID) == id })
		if i < 0 {
			t.Fatalf("no message %s", id)
		}
		return page.UIDs[i]
	}
	read := func(uid uint32, how reading) *model.Message {
		t.Helper()
		return must(c.message(ctx, "INBOX", uid, how))(t)
	}
	warnings := func(m *model.Message, want ...model.TrustWarning) {
		t.Helper()
		if !slices.Equal(m.Trust.Warnings, want) {
			t.Errorf("%q: warnings %+v, want %+v", m.Subject, m.Trust.Warnings, want)
		}
	}

	// DMARC fails, under a "pass" that somebody else's server claims.
	m := read(uidOf("trust-dmarc.seed@lowmail.test"), reading{})
	auth := m.Trust.Auth
	if auth == nil || auth.Server != "mx.lowmail.test" || auth.Verdict != model.VerdictFail || auth.DMARC.Result != model.AuthFail ||
		!slices.Equal(auth.SPF.Details, []string{"smtp.mailfrom=bancoroxo.example"}) {
		t.Errorf("auth %+v", auth)
	}
	warnings(m, model.TrustWarning{Kind: "notAuthenticated"})

	// Another address in the name; replies go elsewhere.
	m = read(uidOf("trust-display.seed@lowmail.test"), reading{})
	warnings(m, model.TrustWarning{Kind: "displayNameAddress", Shown: "suporte@bancoroxo.example", Actual: "atendimento@central-roxo.example"})
	if model.Str(m.Trust.ReplyToDomain) != "gmail.example" || m.Trust.Auth.Verdict != model.VerdictPartial {
		t.Errorf("trust %+v", m.Trust)
	}

	// The domain of the account, almost.
	m = read(uidOf("trust-lookalike.seed@lowmail.test"), reading{})
	warnings(m, model.TrustWarning{Kind: "lookalike", Domain: "1owmail.test", Imitates: "lowmail.test"})

	// A link that says one site and opens another. The mark stays here.
	link := uidOf("trust-link.seed@lowmail.test")
	m = read(link, reading{})
	if html := *m.HTML; m.Trust.LinkMismatches != 1 || strings.Count(html, "data-lm-link-host") != 1 || !strings.Contains(html, `data-lm-link-host="arquivos.example"`) {
		t.Errorf("%d links in %s", m.Trust.LinkMismatches, html)
	}
	warnings(m)
	for _, mode := range []model.ComposeMode{model.ComposeForward, model.ComposeEditAsNew} {
		draft := prepared(t, c, mode, &model.MessageRef{Folder: "INBOX", UID: link})
		if html := *draft.HTML; !strings.Contains(html, "arquivos.example") || strings.Contains(html, "data-lm-link-host") {
			t.Errorf("%s: %s", mode, html)
		}
	}

	// Trackers are blocked even when images are shown.
	tracker := uidOf("trust-tracker.seed@lowmail.test")
	if m = read(tracker, reading{}); m.Trust.Trackers != 2 || m.Trust.BlockedImages != 3 {
		t.Errorf("trust %+v", m.Trust)
	}
	m = read(tracker, reading{allowRemote: true})
	if html := *m.HTML; m.Trust.Trackers != 2 || m.Trust.BlockedImages != 0 || !strings.Contains(html, "https://img.lojaexemplo.example/black-friday.jpg") ||
		strings.Contains(html, "sendgrid") || strings.Contains(html, "px.gif") {
		t.Errorf("trust %+v in %s", m.Trust, html)
	}

	m = read(uidOf("simple0.seed@lowmail.test"), reading{})
	if warnings(m); m.Trust.Auth != nil || m.Trust.LinkMismatches != 0 {
		t.Errorf("trust %+v", m.Trust)
	}

	// The contacts are known domains too.
	rpc[any](t, c, "contacts.save", `{"contact":{"name":"Banco","emails":["fatura@bank.example"]}}`)
	m = read(server.Deliver(alice, "INBOX", []byte("From: Bank <alerts@bnak.example>\r\nSubject: Conta bloqueada\r\n\r\nClique aqui.\r\n")), reading{})
	warnings(m, model.TrustWarning{Kind: "lookalike", Domain: "bnak.example", Imitates: "bank.example"})

	// SPF and DKIM pass, but for the attacker's own domain.
	m = read(server.Deliver(alice, "INBOX", []byte("Authentication-Results: mx.lowmail.test; spf=pass smtp.mailfrom=bounce@evil.example; "+
		"dkim=pass header.d=evil.example; dmarc=none header.from=empresa.com.br\r\nFrom: Diretor <diretor@empresa.com.br>\r\nSubject: Pagamento urgente\r\n\r\nPague hoje.\r\n")), reading{})
	if m.Trust.Auth.Verdict != model.VerdictPartial {
		t.Errorf("auth %+v", m.Trust.Auth)
	}
}

func TestTrustContext(t *testing.T) {
	c := open(t, options(t, startServer(t, func(c *testserver.Config) { c.SeedDemoData = false }), alice, func(o *Options) {
		o.Account.Email = "Alice@Example.COM"
	}))
	rpc[any](t, c, "contacts.save", `{"contact":{"name":"B","emails":["b@bank.example","c@bank.example"]}}`)
	rpc[any](t, c, "identities.save", `{"identity":{"name":"A","email":"a@work.example"}}`)
	got := c.trustContext()
	if !slices.Equal(got.AccountDomains, []string{"example.com", "127.0.0.1"}) || !slices.Equal(got.KnownDomains, []string{"bank.example", "example.com", "work.example"}) {
		t.Errorf("%+v", got)
	}
}

// Text in another charset is shown one mark for each letter, as browsers do.
func TestSourceOfAMessage(t *testing.T) {
	c, server := signIn(t)
	uid := server.Deliver(alice, "INBOX", []byte("Subject: x\r\n\r\nManuten\xe7\xe3o\r\n"))
	got := rpc[map[string]string](t, c, "messages.source", fmt.Sprintf(`{"folder":"INBOX","uid":%d}`, uid))["source"]
	if got != "Subject: x\r\n\r\nManuten\uFFFD\uFFFDo\r\n" {
		t.Errorf("%q", got)
	}
}

// The connection breaks while a message is deleted for good.
func TestDeleteGoesOn(t *testing.T) {
	server := startServer(t)
	var armed atomic.Bool
	c := open(t, options(t, server, alice, func(o *Options) {
		o.Account.IMAP = between(t, o.Account.IMAP, func(client bool, text string) bool {
			return client && strings.Contains(text, "UID EXPUNGE") && armed.CompareAndSwap(true, false)
		})
	}))
	before := mailPage(t, c, "INBOX", 2)
	armed.Store(true)
	if _, err := c.deleteMessages(t.Context(), "INBOX", before.UIDs[:1], true); err != nil {
		t.Fatal(describe(err))
	}
	after := mailPage(t, c, "INBOX", 2)
	if armed.Load() || after.Total != before.Total-1 || after.UIDs[0] != before.UIDs[1] {
		t.Errorf("%d of %d left", after.Total, before.Total)
	}
}
