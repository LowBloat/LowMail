package service

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/compose"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/sieve"
	"github.com/LowBloat/LowMail/internal/testserver"
)

func prepared(t *testing.T, c *Client, mode model.ComposeMode, source *model.MessageRef) model.Draft {
	t.Helper()
	return must(c.prepare(t.Context(), mode, source, true, compose.DefaultQuoteStyle()))(t)
}

// letter is a new message to somebody outside the test server.
func letter(t *testing.T, c *Client, subject string) model.Draft {
	t.Helper()
	draft := prepared(t, c, model.ComposeNew, nil)
	draft.To = []model.Address{model.NewAddress("", "someone@example.com")}
	draft.Subject = subject
	draft.HTML = new("<p>Oi</p>")
	return draft
}

// attachFile uploads a file and adds it to draft.
func attachFile(t *testing.T, c *Client, draft *model.Draft, name, content string) (id string) {
	t.Helper()
	up := must(c.AddUpload(name, "text/plain", []byte(content)))(t)
	draft.Attachments = append(draft.Attachments, model.DraftAttachment{
		AttachmentSource: model.AttachmentSource{Source: model.SourceUpload, ID: up.ID},
		Filename:         up.Filename, ContentType: up.ContentType, Size: up.Size,
	})
	return up.ID
}

// withSubject are the messages of a folder with a subject.
func withSubject(t *testing.T, c *Client, folder, subject string) []model.MessageSummary {
	t.Helper()
	return slices.DeleteFunc(mailPage(t, c, folder, maxPage).Items, func(m model.MessageSummary) bool { return m.Subject != subject })
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func inMs(ms int64) int64 { return nowMS() + ms }

func TestReplySendAndDrafts(t *testing.T) {
	c, server := signIn(t)
	ctx := t.Context()
	original := mailPage(t, c, "INBOX", 5).Items[0]
	draft := prepared(t, c, model.ComposeReply, &model.MessageRef{Folder: "INBOX", UID: original.UID})
	if !strings.HasPrefix(draft.Subject, "Re: ") || draft.To[0].Email != original.From[0].Email {
		t.Fatalf("%q to %+v", draft.Subject, draft.To)
	}
	draft.To = []model.Address{model.NewAddress("Bob", bob), model.NewAddress("", "someone@example.com")}
	draft.Bcc = []model.Address{model.NewAddress("", "hidden@example.com")}
	draft.HTML = new("<p>Obrigado!</p>" + *draft.HTML)
	upload := attachFile(t, c, &draft, "notas.txt", "linha 1\nlinha 2")

	// Saved twice, it is there once.
	first := must(c.saveDraft(ctx, draft))(t)
	second := must(c.saveDraft(ctx, first))(t)
	if first.DraftRef == nil || second.DraftRef == nil || *first.DraftRef == *second.DraftRef || *first.MessageID != *second.MessageID {
		t.Errorf("saved as %+v, then %+v", first.DraftRef, second.DraftRef)
	}
	if n := len(withSubject(t, c, "Drafts", draft.Subject)); n != 1 {
		t.Errorf("%d drafts", n)
	}
	reopened := prepared(t, c, model.ComposeDraft, second.DraftRef)
	if reopened.Subject != draft.Subject || len(reopened.Bcc) != 1 || len(reopened.Attachments) != 1 || reopened.Mode != model.ComposeReply ||
		reopened.Source == nil || reopened.Source.UID != original.UID || *reopened.DraftRef != *second.DraftRef {
		t.Errorf("reopened as %+v", reopened)
	}

	result := must(c.send(ctx, reopened, true))(t)
	if !result.Saved || len(result.Warnings) != 0 || result.MessageID != *second.MessageID {
		t.Errorf("sent: %+v", result)
	}
	// The Bcc recipient is on the envelope only.
	out := server.Outbound()
	sent := out[len(out)-1]
	if !slices.Contains(sent.Rcpt, "someone@example.com") || !slices.Contains(sent.Rcpt, "hidden@example.com") || strings.Contains(string(sent.Raw), "hidden@example.com") {
		t.Errorf("sent to %q: %s", sent.Rcpt, sent.Raw)
	}
	other := open(t, options(t, server, bob))
	got := must(other.message(ctx, "INBOX", mailPage(t, other, "INBOX", 1).UIDs[0], reading{}))(t)
	if got.Subject != draft.Subject || len(got.Attachments) != 1 || model.Str(got.InReplyTo) != model.Str(original.MessageID) {
		t.Errorf("bob got %q with %d files, in reply to %q", got.Subject, len(got.Attachments), model.Str(got.InReplyTo))
	}
	copies := withSubject(t, c, "Sent", draft.Subject)
	if len(copies) != 1 || !copies[0].Flags.Seen {
		t.Fatalf("in Sent: %+v", copies)
	}
	if kept := must(c.message(ctx, "Sent", copies[0].UID, reading{}))(t); len(kept.Bcc) != 1 || kept.Bcc[0].Email != "hidden@example.com" {
		t.Errorf("Bcc %+v in the copy", kept.Bcc)
	}
	if n := len(withSubject(t, c, "Drafts", draft.Subject)); n != 0 {
		t.Errorf("%d drafts left", n)
	}
	if !must(c.summaries(ctx, "INBOX", []uint32{original.UID}))(t)[0].Flags.Answered {
		t.Error("the message is not answered")
	}
	if people := must(c.store.Suggest(c.owner, "hidden", 5))(t); len(people) == 0 {
		t.Error("the recipients were not collected")
	}
	if _, _, ok := c.uploads.get(reopened.Attachments[0].ID); ok {
		t.Error("the file that went out is still there")
	}
	if _, _, ok := c.uploads.get(upload); !ok {
		t.Error("a file of another draft is gone")
	}
}

func TestPrepareWithFiles(t *testing.T) {
	c, server := signIn(t)
	page := mailPage(t, c, "INBOX", maxPage)
	i := slices.IndexFunc(page.Items, func(m model.MessageSummary) bool { return m.HasAttachments })
	source := &model.MessageRef{Folder: "INBOX", UID: page.UIDs[i]}
	forward := prepared(t, c, model.ComposeForward, source)
	if !strings.HasPrefix(forward.Subject, "Fwd: ") || len(forward.Attachments) == 0 {
		t.Errorf("%q with %d files", forward.Subject, len(forward.Attachments))
	}
	whole := prepared(t, c, model.ComposeForwardAttachment, source)
	if len(whole.Attachments) != 1 || whole.Attachments[0].ContentType != "message/rfc822" {
		t.Fatalf("files %+v", whole.Attachments)
	}
	raw := must(c.raw(t.Context(), "INBOX", source.UID))(t)
	if files := must(c.resolveAttachments(t.Context(), whole.Attachments))(t); string(files[0].Bytes) != string(raw) {
		t.Error("the file is not the message")
	}
	if reply := prepared(t, c, model.ComposeReply, source); len(reply.Attachments) != 0 {
		t.Errorf("a reply with files: %+v", reply.Attachments)
	}

	// Sent, the forwarded message says so.
	whole.To = []model.Address{model.NewAddress("", "someone@example.com")}
	if result := must(c.send(t.Context(), whole, false))(t); result.Saved || len(result.Warnings) != 0 {
		t.Errorf("sent: %+v", result)
	}
	if !must(c.summaries(t.Context(), "INBOX", []uint32{source.UID}))(t)[0].Flags.Forwarded {
		t.Error("the message is not forwarded")
	}
	out := server.Outbound()
	if n := len(withSubject(t, c, "Sent", whole.Subject)); n != 0 || !strings.Contains(string(out[len(out)-1].Raw), "message/rfc822") {
		t.Errorf("%d copies nobody asked for", n)
	}

	// Files straight from messages, as the interface can also name them.
	m := must(c.message(t.Context(), "INBOX", source.UID, reading{}))(t)
	k := slices.IndexFunc(m.Attachments, func(a model.AttachmentInfo) bool { return !a.Inline })
	files := must(c.resolveAttachments(t.Context(), []model.DraftAttachment{
		{AttachmentSource: model.AttachmentSource{Source: model.SourcePart, Folder: "INBOX", UID: source.UID, Part: m.Attachments[k].Part}, Filename: "a", ContentType: "x/y"},
		{AttachmentSource: model.AttachmentSource{Source: model.SourceMessage, Folder: "INBOX", UID: source.UID}, Filename: "b", Inline: true, ContentID: new("cid")},
	}))(t)
	if len(files) != 2 || uint64(len(files[0].Bytes)) != m.Attachments[k].Size || files[0].Filename != "a" || files[0].ContentType != "x/y" ||
		string(files[1].Bytes) != string(raw) || !files[1].Inline || model.Str(files[1].ContentID) != "cid" {
		t.Errorf("files %+v", files)
	}
}

// Who a message is from, and what the identity adds to it.
func TestIdentityOfAMessage(t *testing.T) {
	c, server := signIn(t)
	work := rpc[model.Identity](t, c, "identities.save", `{"identity":{"name":"Work","email":"Work@lowmail.test","bcc":" archive@example.com ","replyTo":"desk@example.com"}}`)
	for name, change := range map[string]func(d *model.Draft){
		"by identity": func(d *model.Draft) { d.IdentityID = &work.ID; d.From = nil },
		"by address": func(d *model.Draft) {
			d.IdentityID = new("gone")
			d.From = new(model.NewAddress("", "wORK@lowmail.test"))
		},
	} {
		draft := letter(t, c, name)
		change(&draft)
		must(c.send(t.Context(), draft, false))(t)
		out := server.Outbound()
		sent := out[len(out)-1]
		if raw := string(sent.Raw); sent.From != "Work@lowmail.test" || !slices.Contains(sent.Rcpt, "archive@example.com") ||
			!strings.Contains(raw, "desk@example.com") || strings.Contains(raw, "archive@example.com") {
			t.Errorf("%s: from %q to %q: %s", name, sent.From, sent.Rcpt, raw)
		}
	}
	draft := letter(t, c, "default")
	draft.IdentityID, draft.From = nil, new(model.NewAddress("Nobody", "nobody@example.com"))
	if from, identity, err := c.sender(&draft); err != nil || identity == nil || !identity.IsDefault || from.Email != identity.Email {
		t.Errorf("from %+v, %v", from, err)
	}
	// The copy that is only checked shares its lists with the draft.
	draft.IdentityID = &work.ID
	draft.Bcc = append(make([]model.Address, 0, 4), model.NewAddress("", "x@example.com"))
	check := draft
	if _, _, err := c.envelope(&check); err != nil || len(check.Bcc) != 2 || len(draft.Bcc) != 1 || draft.Bcc[:2][1].Email != "" || len(draft.ReplyTo) != 0 {
		t.Errorf("checked: %+v and %+v, %v", check.Bcc, draft.Bcc[:2], err)
	}
}

func TestSendRefusals(t *testing.T) {
	c, server := signIn(t)
	before := len(server.Outbound())
	for name, c2 := range map[string]struct {
		change func(d *model.Draft)
		kind   apperr.Kind
		text   string
	}{
		"nobody":      {func(d *model.Draft) { d.To = nil }, apperr.Invalid, "Add at least one recipient."},
		"bad address": {func(d *model.Draft) { d.Cc = []model.Address{model.NewAddress("", "not an address")} }, apperr.Invalid, ""},
		"no file": {func(d *model.Draft) {
			d.Attachments = []model.DraftAttachment{{AttachmentSource: model.AttachmentSource{Source: model.SourceUpload, ID: "gone"}, Filename: "x.txt"}}
		}, apperr.NotFound, `The attached file "x.txt" expired. Attach it again.`},
	} {
		draft := letter(t, c, name)
		c2.change(&draft)
		wantError(t, errorOf(c.send(t.Context(), draft, true)), c2.kind, c2.text)
		wantError(t, errorOf(c.sendLater(draft, true, inMs(5000))), c2.kind, c2.text)
	}
	if e := rpcError(t, c, "messages.sendLater", `{"draft":{"to":[{"email":"bob@lowmail.test"}]}}`); e.Kind != apperr.Invalid || e.Message != "Say when to send the message." {
		t.Errorf("without a time: %v", e)
	}
	if n := len(server.Outbound()); n != before || len(c.outbox.List()) != 0 {
		t.Errorf("%d went out, %d wait", n-before, len(c.outbox.List()))
	}
}

// An idle connection that the server dropped, and the copy in Sent was lost
// (MXRoute did this): saving connects again, and never stores it twice.
func TestSavesSurviveDroppedConnections(t *testing.T) {
	c, server := signIn(t)
	mailPage(t, c, "Sent", 1)
	mailPage(t, c, "Drafts", 1)
	server.DropConnections()
	saved := must(c.saveDraft(t.Context(), letter(t, c, "Depois da queda")))(t)
	if n := len(withSubject(t, c, "Drafts", "Depois da queda")); saved.DraftRef == nil || n != 1 {
		t.Errorf("%d drafts, %+v", n, saved.DraftRef)
	}
	server.DropConnections()
	if result := must(c.send(t.Context(), saved, true))(t); !result.Saved {
		t.Errorf("sent: %+v", result)
	}
	if n := len(withSubject(t, c, "Sent", "Depois da queda")); n != 1 {
		t.Errorf("%d copies in Sent", n)
	}
}

// losing is a way to the mail server that loses the answer to the next APPEND
// after armed is set, and the connection with it.
func losing(t *testing.T, to model.Endpoint, armed <-chan struct{}) model.Endpoint {
	return between(t, to, func(client bool, text string) bool {
		if client || !strings.Contains(text, "APPENDUID") {
			return false
		}
		select {
		case <-armed:
			return true
		default:
			return false
		}
	})
}

// The server stored the message, but its answer was lost.
func TestAppendIsNotRepeated(t *testing.T) {
	server := startServer(t)
	armed := make(chan struct{}, 1)
	c := open(t, options(t, server, alice, func(o *Options) { o.Account.IMAP = losing(t, o.Account.IMAP, armed) }))
	draft := letter(t, c, "Uma vez")
	armed <- struct{}{}
	first := must(c.saveDraft(t.Context(), draft))(t)
	if drafts := withSubject(t, c, "Drafts", "Uma vez"); len(drafts) != 1 || first.DraftRef == nil || drafts[0].UID != first.DraftRef.UID {
		t.Fatalf("%d drafts, %+v", len(drafts), first.DraftRef)
	}
	// Again, over the first one: the message found has to be the new one, for
	// the first has the same Message-ID.
	first.HTML = new("<p>Mais texto</p>")
	armed <- struct{}{}
	second := must(c.saveDraft(t.Context(), first))(t)
	drafts := withSubject(t, c, "Drafts", "Uma vez")
	if len(drafts) != 1 || second.DraftRef == nil || drafts[0].UID != second.DraftRef.UID || second.DraftRef.UID == first.DraftRef.UID {
		t.Fatalf("%d drafts, %+v", len(drafts), second.DraftRef)
	}
	if m := must(c.message(t.Context(), "Drafts", drafts[0].UID, reading{}))(t); !strings.Contains(model.Str(m.HTML), "Mais texto") {
		t.Errorf("saved %q", model.Str(m.HTML))
	}
}

// The server took the message and hung up without saying so.
func TestSendInDoubt(t *testing.T) {
	server := startServer(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				b := make([]byte, 64<<10)
				conn.Write([]byte("220 hi\r\n"))
				for {
					n, err := conn.Read(b)
					switch line := string(b[:n]); {
					case err != nil || strings.HasSuffix(line, "\r\n.\r\n"):
						return
					case strings.HasPrefix(line, "DATA"):
						conn.Write([]byte("354 go on\r\n"))
					default:
						conn.Write([]byte("250 AUTH PLAIN\r\n"))
					}
				}
			}()
		}
	}()
	c := open(t, options(t, server, alice, func(o *Options) {
		o.Account.SMTP = endpoint(l.Addr().(*net.TCPAddr).AddrPort())
		o.Account.SMTPAuth = false
	}))
	_, err = c.send(t.Context(), letter(t, c, "Talvez"), true)
	wantError(t, err, apperr.Network, "Could not reach the outgoing server.")
	if !errors.Is(err, scheduled.ErrInDoubt) {
		t.Errorf("not in doubt: %v", err)
	}
	if n := len(withSubject(t, c, "Sent", "Talvez")); n != 0 {
		t.Errorf("%d copies in Sent", n)
	}
	c2 := open(t, options(t, server, alice, func(o *Options) { o.Account.SMTP = unreachable(t) }))
	if _, err := c2.send(t.Context(), letter(t, c2, "Não"), true); err == nil || errors.Is(err, scheduled.ErrInDoubt) {
		t.Errorf("a server that never answered: %v", err)
	}
}

func TestReadReceipt(t *testing.T) {
	c, server := signIn(t)
	uid := server.Deliver(alice, "INBOX", []byte("From: Boss <boss@example.com>\r\nTo: "+alice+"\r\nSubject: Leia\r\nMessage-ID: <r@example.com>\r\n"+
		"Disposition-Notification-To: boss@example.com\r\n\r\nx\r\n"))
	if err := c.sendReceipt(t.Context(), "INBOX", uid); err != nil {
		t.Fatal(describe(err))
	}
	out := server.Outbound()
	receipt := out[len(out)-1]
	if receipt.From != alice || !slices.Equal(receipt.Rcpt, []string{"boss@example.com"}) || !strings.Contains(string(receipt.Raw), "disposition-notification") {
		t.Errorf("from %q to %q: %s", receipt.From, receipt.Rcpt, receipt.Raw)
	}
	other := mailPage(t, c, "INBOX", 1).UIDs[0]
	if other == uid {
		other = mailPage(t, c, "INBOX", 2).UIDs[1]
	}
	wantError(t, c.sendReceipt(t.Context(), "INBOX", other), apperr.Invalid, "The message did not ask for a read receipt.")
}

func TestFilters(t *testing.T) {
	c, server := signIn(t)
	ctx := t.Context()
	state := must(c.filters(ctx))(t)
	if !slices.Contains(state.Extensions, "fileinto") {
		t.Errorf("extensions %q", state.Extensions)
	}
	rule := sieve.Rule{
		ID: "1", Name: "Boletos", Enabled: true, MatchAll: true, Stop: true,
		Conditions: []sieve.Condition{{Field: sieve.FieldSubject, Op: sieve.OpContains, Value: "boleto"}},
		Actions:    []sieve.Action{{Type: sieve.ActionMove, Folder: "Projetos/Clientes"}},
	}
	filters := state.Filters
	filters.Rules = append(filters.Rules, rule)
	filters.Vacation = sieve.Vacation{Enabled: true, Subject: "Ausente", Body: "Volto logo", Days: 1}
	if err := c.saveFilters(ctx, &filters); err != nil {
		t.Fatal(describe(err))
	}
	if !slices.ContainsFunc(server.SieveScripts(alice), func(s testserver.SieveScript) bool { return s.Name == "lowmail" && s.Active }) {
		t.Errorf("scripts %+v", server.SieveScripts(alice))
	}
	if back := must(c.filters(ctx))(t).Filters; len(back.Rules) != 1 || back.Rules[0].Name != "Boletos" || !back.Vacation.Enabled {
		t.Errorf("read back %+v", back)
	}
	// It would throw away every message.
	rule.Conditions = []sieve.Condition{{Field: sieve.FieldSize, Op: sieve.OpOver, Value: "grande"}}
	rule.Actions = []sieve.Action{{Type: sieve.ActionDiscard}}
	filters.Rules = []sieve.Rule{rule}
	wantError(t, c.saveFilters(ctx, &filters), apperr.Invalid, `"Boletos" has no condition`)
	if back := must(c.filters(ctx))(t).Filters; back.Rules[0].Actions[0].Type != sieve.ActionMove {
		t.Errorf("saved %+v", back.Rules)
	}
	none := open(t, options(t, server, alice, func(o *Options) { o.Account.Sieve = nil }))
	wantError(t, errorOf(none.filters(ctx)), apperr.Unsupported, "")
}

func TestHeldMessage(t *testing.T) {
	c, server := signIn(t)
	original := mailPage(t, c, "INBOX", 5).Items[0]
	draft := prepared(t, c, model.ComposeReply, &model.MessageRef{Folder: "INBOX", UID: original.UID})
	draft.To = []model.Address{model.NewAddress("", "someone@example.com")}
	draft.Subject = "Segura e envia"
	saved := must(c.saveDraft(t.Context(), draft))(t)
	before := len(server.Outbound())
	events, stop := c.Subscribe()
	defer stop()

	item := must(c.sendLater(saved, true, inMs(300)))(t)
	if item.Status != model.OutboxWaiting || len(c.outbox.List()) != 1 || len(server.Outbound()) != before {
		t.Errorf("held: %+v", item)
	}
	sent := waitEvent[model.EventOutboxSent](t, events, nil)
	if sent.ID != item.ID || sent.Subject != draft.Subject || !sent.Result.Saved {
		t.Errorf("sent: %+v", sent)
	}
	out := server.Outbound()
	if len(c.outbox.List()) != 0 || len(out) != before+1 || !slices.Contains(out[before].Rcpt, "someone@example.com") {
		t.Errorf("%d went out", len(out)-before)
	}
	// Exactly like one sent at once.
	if s, d := len(withSubject(t, c, "Sent", draft.Subject)), len(withSubject(t, c, "Drafts", draft.Subject)); s != 1 || d != 0 {
		t.Errorf("%d in Sent, %d in Drafts", s, d)
	}
	if !must(c.summaries(t.Context(), "INBOX", []uint32{original.UID}))(t)[0].Flags.Answered {
		t.Error("the message is not answered")
	}
}

func TestCancelledMessageComesBack(t *testing.T) {
	c, server := signIn(t)
	identities := must(c.identities())(t)
	identities[0].Bcc = new("archive@example.com")
	must(c.store.SaveIdentity(c.owner, identities[0]))(t)
	draft := prepared(t, c, model.ComposeReply, &model.MessageRef{Folder: "INBOX", UID: mailPage(t, c, "INBOX", 1).UIDs[0]})
	draft.To = []model.Address{model.NewAddress("Bob", bob)}
	draft.Cc = []model.Address{model.NewAddress("", "carol@example.com")}
	draft.Bcc = []model.Address{model.NewAddress("", "hidden@example.com")}
	draft.Subject = "Desfazer"
	draft.HTML = new(`<p>Oi <img src="data:image/png;base64,iVBORw0KGgo="></p>`)
	draft.Priority = model.PriorityHigh
	draft.RequestReceipt = true
	upload := attachFile(t, c, &draft, "notas.txt", "linha")
	before := len(server.Outbound())

	// Through the API, as the interface does.
	params := map[string]any{"draft": draft, "saveCopy": true, "delaySeconds": 2}
	item := rpc[model.OutboxItem](t, c, "messages.sendLater", jsonText(t, params))
	if waiting := rpc[[]model.OutboxItem](t, c, "messages.outbox", `{}`); item.Status != model.OutboxWaiting || len(waiting) != 1 {
		t.Errorf("%+v, %d wait", item, len(waiting))
	}
	back := rpc[model.Draft](t, c, "messages.cancelSend", fmt.Sprintf(`{"id":%q}`, item.ID))
	// Nothing was added to it, such as the automatic Bcc of the identity.
	if got, want := jsonText(t, back), jsonText(t, draft); got != want {
		t.Errorf("came back as\n%s\nwant\n%s", got, want)
	}
	if _, _, ok := c.uploads.get(upload); !ok {
		t.Error("its file is gone")
	}
	if e := rpcError(t, c, "messages.cancelSend", fmt.Sprintf(`{"id":%q}`, item.ID)); e.Kind != apperr.NotFound {
		t.Errorf("again: %v", e)
	}
	c.FlushOutbox(t.Context())
	if n := len(server.Outbound()); n != before {
		t.Errorf("%d went out", n-before)
	}
}

func TestCloseSendsHeldMessages(t *testing.T) {
	c, server := signIn(t)
	before := len(server.Outbound())
	must(c.sendLater(letter(t, c, "Antes de sair"), true, inMs(60_000)))(t)
	started := time.Now()
	c.Close()
	if n := len(server.Outbound()); n != before+1 || time.Since(started) > patience || len(c.outbox.List()) != 0 {
		t.Errorf("%d went out after %v", n-before, time.Since(started))
	}
	if n := len(withSubject(t, open(t, options(t, server, alice)), "Sent", "Antes de sair")); n != 1 {
		t.Errorf("%d copies in Sent", n)
	}
}

func TestFailedSend(t *testing.T) {
	t.Run("without a server", func(t *testing.T) {
		c, server := signIn(t)
		events, stop := c.Subscribe()
		defer stop()
		item := must(c.sendLater(letter(t, c, "Sem servidor"), true, inMs(200)))(t)
		server.Shutdown()
		failed := waitEvent[model.EventOutboxFailed](t, events, nil)
		if failed.ID != item.ID || failed.Subject != "Sem servidor" || !failed.Error.IsConnection() || failed.SavedInDrafts {
			t.Errorf("failed: %+v", failed)
		}
		if list := c.outbox.List(); len(list) != 1 || list[0].Status != model.OutboxFailed || c.outbox.Pending() != 0 {
			t.Errorf("in the outbox: %+v", list)
		}
		if back := must(c.outbox.Cancel(item.ID))(t); back.Subject != "Sem servidor" || len(c.outbox.List()) != 0 {
			t.Errorf("came back as %+v", back)
		}
	})
	t.Run("refused", func(t *testing.T) {
		c, _ := signIn(t)
		events, stop := c.Subscribe()
		defer stop()
		draft := letter(t, c, "Recusada")
		draft.To = nil // more than the test server takes
		for i := range 101 {
			draft.To = append(draft.To, model.NewAddress("", fmt.Sprintf("pessoa%d@example.com", i)))
		}
		item := must(c.sendLater(draft, true, inMs(100)))(t)
		if failed := waitEvent[model.EventOutboxFailed](t, events, nil); failed.ID != item.ID || !failed.SavedInDrafts || failed.Error.Kind != apperr.Server {
			t.Errorf("failed: %+v", failed)
		}
		// It goes on from the copy in Drafts, so sending it replaces that.
		drafts := withSubject(t, c, "Drafts", "Recusada")
		back := must(c.outbox.Cancel(item.ID))(t)
		if len(drafts) != 1 || back.DraftRef == nil || back.DraftRef.UID != drafts[0].UID || len(back.To) != 101 {
			t.Errorf("%d drafts, came back as %+v with %d recipients", len(drafts), back.DraftRef, len(back.To))
		}
	})
}

// What was sent is out: the page that asked and went away changes nothing
// about the copy in Sent.
func TestSendGoesOnWithoutTheCaller(t *testing.T) {
	server := startServer(t)
	ctx, cancel := context.WithCancel(t.Context())
	c := open(t, options(t, server, alice, func(o *Options) {
		o.Account.SMTP = between(t, o.Account.SMTP, func(client bool, text string) bool {
			if client && strings.HasPrefix(text, "MAIL FROM") {
				cancel()
			}
			return false
		})
	}))
	before := len(server.Outbound())
	result := must(c.send(ctx, letter(t, c, "Fechou a aba"), true))(t)
	if ctx.Err() == nil || !result.Saved || len(server.Outbound()) != before+1 {
		t.Errorf("sent: %+v", result)
	}

	// Who left before that gave up: the message is still a draft.
	draft := letter(t, c, "Desistiu")
	_, err := c.sendResolved(ctx, draft, nil, true)
	wantError(t, err, apperr.Network, "")
	if errors.Is(err, scheduled.ErrInDoubt) || len(server.Outbound()) != before+1 {
		t.Errorf("sent for nobody: %v", err)
	}
}

// An APPEND is tried again only when it may have arrived.
func TestAppendWithoutAServer(t *testing.T) {
	server := startServer(t)
	var down atomic.Bool
	var refused atomic.Int32
	c := open(t, options(t, server, alice, func(o *Options) {
		o.PoolSize = 1
		o.Account.IMAP = between(t, o.Account.IMAP, func(client bool, text string) bool {
			if down.Load() && strings.HasPrefix(text, "* OK") {
				refused.Add(1)
			}
			return down.Load()
		})
	}))
	folderNames(t, c)
	down.Store(true)
	// The connection of the sign-in ends here.
	if _, err := c.quota(t.Context()); err == nil {
		t.Fatal("the server is still there")
	}
	refused.Store(0)
	_, err := c.appendUnique(t.Context(), "Drafts", nil, []byte("Subject: x\r\n\r\nx\r\n"), "x@example.com")
	wantError(t, err, apperr.Network, "")
	if n := refused.Load(); n != 1 {
		t.Errorf("connected %d times", n)
	}
}

// Where the copy in Sent cannot be kept, the message still went out.
func TestSentCopyFails(t *testing.T) {
	c, server := signIn(t)
	draft := letter(t, c, "Sem cópia")
	if err := c.deleteFolder(t.Context(), "Sent"); err != nil {
		t.Fatal(err)
	}
	// As another program would leave it: the list last seen has it.
	c.folders.Store(must(c.folderList(t.Context()))(t))
	list := *c.folders.Load()
	list.Folders = append(slices.Clone(list.Folders), model.Folder{Path: "Sent", Role: model.RoleSent, Selectable: true})
	c.folders.Store(&list)
	before := len(server.Outbound())
	result := must(c.send(t.Context(), draft, true))(t)
	if result.Saved || !slices.Equal(result.Warnings, []string{"sentCopyFailed"}) || len(server.Outbound()) != before+1 {
		t.Errorf("sent: %+v", result)
	}
}
