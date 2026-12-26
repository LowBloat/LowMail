package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/compose"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/pgp"
	"github.com/LowBloat/LowMail/internal/sanitize"
	"github.com/LowBloat/LowMail/internal/scheduled"
	"github.com/LowBloat/LowMail/internal/sieve"
	"github.com/LowBloat/LowMail/internal/smtp"
	"github.com/LowBloat/LowMail/internal/unsubscribe"
)

// identities are the senders the user writes as: at least one, made from the
// account the first time.
func (c *Client) identities() ([]model.Identity, error) {
	a := c.Account()
	return c.store.IdentitiesOrDefault(c.owner, a.Email, a.Name)
}

// myAddresses are the account's address and those of its identities, in lower
// case.
func (c *Client) myAddresses() map[string]bool {
	mine := map[string]bool{netx.LowerASCII(c.Account().Email): true}
	// Without the identities the account's own address still counts.
	list, _ := c.identities()
	for _, i := range list {
		mine[netx.LowerASCII(i.Email)] = true
	}
	return mine
}

func sameAddress(a, b string) bool { return netx.LowerASCII(a) == netx.LowerASCII(b) }

// ---- starting a message

// prepare is a new message, or an answer to, a copy of or the draft in
// source. Files that go along are uploads by then.
func (c *Client) prepare(ctx context.Context, mode model.ComposeMode, source *model.MessageRef, html bool, style compose.QuoteStyle) (_ model.Draft, err error) {
	identities, err := c.identities()
	if err != nil {
		return model.Draft{}, err
	}
	if source == nil || mode == model.ComposeNew {
		return c.newDraft(identities, html), nil
	}
	// The original as stored, which is forwarded as a file as it is, and as
	// read: an encrypted message is quoted from its decrypted content.
	stored, err := c.raw(ctx, source.Folder, source.UID)
	if err != nil {
		return model.Draft{}, err
	}
	raw, err := c.readableRaw(ctx, source.Folder, source.UID)
	if err != nil {
		return model.Draft{}, err
	}
	original, err := message.Parse(raw, source.Folder, source.UID, model.Flags{}, message.ReadOptions{AllowRemote: style.RemoteImages})
	if err != nil {
		return model.Draft{}, err
	}
	c.openInline(raw, original)
	if p := original.PGP; p != nil && p.Encrypted && (p.Decryption == nil || *p.Decryption != model.Decrypted) {
		return model.Draft{}, apperr.NewInvalid("Unlock your OpenPGP key to open this message.").WithDetail("pgp-locked")
	}
	if original.HTML != nil {
		// The engine's link marks are for the reading pane only.
		original.HTML = new(sanitize.StripLinkMarks(sanitize.StripStyleBlocks(*original.HTML)))
	}
	draft := compose.Prepare(mode, original, *source, identities, style, html)
	if mode == model.ComposeDraft {
		draft.DraftRef = source
	} else {
		reply := mode == model.ComposeReply || mode == model.ComposeReplyAll
		draft.PGP = c.pgpDefaults(&draft, reply && pgp.IsEncrypted(stored))
	}

	attach := func(name, contentType string, data []byte) error {
		up, err := c.uploads.add(name, contentType, data)
		if err == nil {
			draft.Attachments = append(draft.Attachments, model.DraftAttachment{
				AttachmentSource: model.AttachmentSource{Source: model.SourceUpload, ID: up.ID},
				Filename:         up.Filename, ContentType: up.ContentType, Size: up.Size,
			})
		}
		return err
	}
	defer func() {
		if err != nil {
			c.forgetUploads(&draft)
		}
	}()
	switch mode {
	case model.ComposeForward, model.ComposeEditAsNew, model.ComposeDraft:
		for _, a := range original.Attachments {
			if a.Inline {
				continue
			}
			file, err := message.ExtractPart(raw, a.Part)
			if err != nil {
				return model.Draft{}, err
			}
			// A small file must not keep the whole message in memory.
			if err := attach(file.Name, file.ContentType, bytes.Clone(file.Data)); err != nil {
				return model.Draft{}, err
			}
		}
	case model.ComposeForwardAttachment:
		// As stored: an encrypted original stays encrypted.
		if err := attach(EMLName(stored), "message/rfc822", stored); err != nil {
			return model.Draft{}, err
		}
	}
	return draft, nil
}

func (c *Client) newDraft(identities []model.Identity, html bool) model.Draft {
	draft := model.Draft{Mode: model.ComposeNew}
	if i := max(slices.IndexFunc(identities, isDefault), 0); i < len(identities) {
		draft.IdentityID = &identities[i].ID
		draft.From = new(model.NewAddress(identities[i].Name, identities[i].Email))
	}
	if html {
		draft.HTML = new("")
	}
	draft.PGP = c.pgpDefaults(&draft, false)
	return draft
}

func isDefault(i model.Identity) bool { return i.IsDefault }

// forgetUploads removes the uploaded files of a draft that does not need them
// any more.
func (c *Client) forgetUploads(draft *model.Draft) {
	for _, a := range draft.Attachments {
		if a.Source == model.SourceUpload {
			c.uploads.remove(a.ID)
		}
	}
}

// ---- who it is from and goes to

// sender is who draft goes out as, and the identity, if it is one.
func (c *Client) sender(draft *model.Draft) (from model.Address, identity *model.Identity, err error) {
	identities, err := c.identities()
	if err != nil {
		return from, nil, err
	}
	for _, wanted := range []func(i model.Identity) bool{
		func(i model.Identity) bool { return draft.IdentityID != nil && i.ID == *draft.IdentityID },
		func(i model.Identity) bool { return draft.From != nil && sameAddress(i.Email, draft.From.Email) },
		isDefault,
	} {
		if i := slices.IndexFunc(identities, wanted); i >= 0 {
			identity = &identities[i]
			return model.NewAddress(identity.Name, identity.Email), identity, nil
		}
	}
	if draft.From != nil {
		return *draft.From, nil, nil
	}
	return c.accountAddress(), nil, nil
}

func (c *Client) accountAddress() model.Address {
	a := c.Account()
	return model.NewAddress(a.Name, a.Email)
}

// answersAs is who the user answers a message as: the address it was sent to.
func (c *Client) answersAs(original *model.Message) (model.Address, error) {
	identities, err := c.identities()
	if err != nil {
		return model.Address{}, err
	}
	if i := compose.PickIdentity(original, identities); i != nil {
		return model.NewAddress(i.Name, i.Email), nil
	}
	return c.accountAddress(), nil
}

// envelope adds the automatic Bcc and Reply-To of the identity to draft,
// checks every address and returns the sender and the recipients. It changes
// draft only by replacing its slices, so a copy of a draft can be given to
// it just to check.
func (c *Client) envelope(draft *model.Draft) (from model.Address, recipients []string, err error) {
	from, identity, err := c.sender(draft)
	if err != nil {
		return from, nil, err
	}
	if identity != nil {
		bcc := strings.TrimSpace(model.Str(identity.Bcc))
		if bcc != "" && !slices.ContainsFunc(draft.Bcc, func(a model.Address) bool { return sameAddress(a.Email, bcc) }) {
			draft.Bcc = append(slices.Clip(draft.Bcc), model.NewAddress("", bcc))
		}
		replyTo := strings.TrimSpace(model.Str(identity.ReplyTo))
		if replyTo != "" && len(draft.ReplyTo) == 0 {
			draft.ReplyTo = []model.Address{model.NewAddress("", replyTo)}
		}
	}
	recipients = compose.EnvelopeRecipients(draft)
	if len(recipients) == 0 {
		return from, nil, apperr.NewInvalid("Add at least one recipient.")
	}
	for _, r := range recipients {
		if err := address.Validate(r); err != nil {
			return from, nil, err
		}
	}
	return from, recipients, address.Validate(from.Email)
}

// ---- drafts

// appendUnique stores a message in folder and returns its UID there, 0 when
// it is not known. After a lost connection it looks for messageID before it
// tries again, so the message is never stored twice.
func (c *Client) appendUnique(ctx context.Context, folder string, flags []string, raw []byte, messageID string) (uid uint32, err error) {
	return c.appendAfter(ctx, folder, flags, raw, messageID, 0)
}

// appendAfter is appendUnique in a folder that may have earlier messages with
// the same messageID, the newest with the UID last.
func (c *Client) appendAfter(ctx context.Context, folder string, flags []string, raw []byte, messageID string, last uint32) (uid uint32, err error) {
	for again := false; ; again = true {
		connected := false
		uid, err = c.withConn(ctx, once, func(ctx context.Context, conn *imap.Conn) (uint32, error) {
			connected = true
			find := func() (uint32, error) {
				if _, err := conn.Select(ctx, folder); err != nil {
					return 0, err
				}
				uid, _, err := conn.FindByMessageID(ctx, messageID)
				return uid, err
			}
			if again {
				if uid, err := find(); err != nil || uid > last {
					return uid, err
				}
			}
			at, err := conn.Append(ctx, folder, flags, raw)
			if err != nil {
				return 0, err
			}
			if at != nil {
				return at.UID, nil
			}
			return find()
		})
		if again || !connected || !apperr.IsConnection(err) || ctx.Err() != nil {
			return uid, err
		}
	}
}

// saveDraft saves draft in Drafts, in place of its last save, and returns it
// with its new DraftRef.
func (c *Client) saveDraft(ctx context.Context, draft model.Draft) (model.Draft, error) {
	from, identity, err := c.sender(&draft)
	if err != nil {
		return model.Draft{}, err
	}
	files, err := c.resolveAttachments(ctx, draft.Attachments)
	if err != nil {
		return model.Draft{}, err
	}
	meta := compose.DraftMeta{
		Source: draft.Source, Mode: draft.Mode, HTML: draft.HTML != nil,
		RequestReceipt: draft.RequestReceipt, FollowUp: draft.FollowUp, PGP: draft.PGP,
	}
	if identity != nil {
		meta.IdentityID = &identity.ID
	}
	built, err := compose.Build(&draft, from, files, true, &meta)
	if err != nil {
		return model.Draft{}, err
	}
	drafts, err := c.ensureRole(ctx, model.RoleDrafts)
	if err != nil {
		return model.Draft{}, err
	}
	// A message to be encrypted is kept encrypted to the sender.
	raw, err := c.pgpOutgoing(&draft, from, built.Raw, pgp.PurposeDraft)
	if err != nil {
		return model.Draft{}, err
	}

	// A page that closes does not leave the draft half saved, or twice.
	ctx, done := c.mustFinish(ctx)
	defer done()
	old := draft.DraftRef
	// Every save of a draft has the same Message-ID.
	last := uint32(0)
	if old != nil && old.Folder == drafts {
		last = old.UID
	}
	uid, err := c.appendAfter(ctx, drafts, []string{`\Draft`, `\Seen`}, raw, built.MessageID, last)
	if err != nil {
		return model.Draft{}, err
	}
	draft.DraftRef = nil
	if uid != 0 {
		draft.DraftRef = &model.MessageRef{Folder: drafts, UID: uid}
	}
	if old != nil && (draft.DraftRef == nil || *old != *draft.DraftRef) {
		c.discardDraft(ctx, *old)
	}
	draft.MessageID = &built.MessageID
	draft.From = &from
	c.emit(model.EventFolderChanged{Folder: drafts})
	return draft, nil
}

func (c *Client) discardDraft(ctx context.Context, ref model.MessageRef) error {
	_, err := c.deleteMessages(ctx, ref.Folder, []uint32{ref.UID}, true)
	return err
}

// ---- sending

// send sends draft now: SMTP, copy in Sent (saveCopy), flags of the message
// it answers, the draft removed, reminder, addresses collected.
func (c *Client) send(ctx context.Context, draft model.Draft, saveCopy bool) (model.SendResult, error) {
	// Before the files are fetched, so that a bad address fails fast.
	check := draft
	if _, _, err := c.envelope(&check); err != nil {
		return model.SendResult{}, err
	}
	files, err := c.resolveAttachments(ctx, draft.Attachments)
	if err != nil {
		return model.SendResult{}, err
	}
	return c.sendResolved(ctx, draft, files, saveCopy)
}

// The warnings of a message that went out (SendResult.Warnings).
const (
	warnNotSaved     = "sentCopyFailed"
	warnNoSentFolder = "noSentFolder"
)

// sendResolved is send with the files at hand, in the order of the draft's
// attachments. Nothing goes out when ctx ended before; from SMTP on it goes on
// even when ctx ends (mustFinish), and what fails after that is a warning, not
// an error: the message is out.
func (c *Client) sendResolved(ctx context.Context, draft model.Draft, files []model.ResolvedAttachment, saveCopy bool) (model.SendResult, error) {
	fail := func(err error) (model.SendResult, error) { return model.SendResult{}, err }
	from, recipients, err := c.envelope(&draft)
	if err != nil {
		return fail(err)
	}
	build := func(purpose pgp.Purpose) (compose.Built, error) {
		// The copy that goes out does not name the Bcc recipients.
		built, err := compose.Build(&draft, from, files, purpose != pgp.PurposeSend, nil)
		if err == nil {
			built.Raw, err = c.pgpOutgoing(&draft, from, built.Raw, purpose)
		}
		return built, err
	}
	outgoing, err := build(pgp.PurposeSend)
	if err != nil {
		return fail(err)
	}
	draft.MessageID = &outgoing.MessageID
	// Both before anything goes out: an error means that nothing was sent.
	var sentCopy compose.Built
	if saveCopy {
		if sentCopy, err = build(pgp.PurposeSentCopy); err != nil {
			return fail(err)
		}
	}

	if ctx.Err() != nil {
		return fail(apperr.From(ctx.Err()))
	}
	ctx, done := c.mustFinish(ctx)
	defer done()
	if err := c.handOver(ctx, from.Email, recipients, outgoing.Raw); err != nil {
		return fail(err)
	}
	result := model.SendResult{MessageID: outgoing.MessageID}
	var saved *model.MessageRef
	if saveCopy {
		at, warning := c.saveSent(ctx, sentCopy)
		if result.Saved = warning == ""; !result.Saved {
			result.Warnings = append(result.Warnings, warning)
		} else if at.UID != 0 {
			saved = &at
		}
	}
	if draft.Source != nil {
		var change flagChange
		switch draft.Mode {
		case model.ComposeReply, model.ComposeReplyAll:
			change.Answered = new(true)
		case model.ComposeForward, model.ComposeForwardAttachment:
			change.Forwarded = new(true)
		}
		c.setFlags(ctx, draft.Source.Folder, []uint32{draft.Source.UID}, change)
	}
	if draft.DraftRef != nil {
		c.discardDraft(ctx, *draft.DraftRef)
	}
	c.recordSentFollowUp(&draft, outgoing.MessageID, saved)
	if err := c.store.Collect(c.owner, slices.Concat(draft.To, draft.Cc, draft.Bcc)); err != nil {
		slog.Warn("addresses not collected", "error", err)
	}
	c.forgetUploads(&draft)
	return result, nil
}

// handOver gives a message to the outgoing server.
func (c *Client) handOver(ctx context.Context, from string, recipients []string, raw []byte) error {
	a := c.Account()
	err := smtp.Send(ctx, &a, c.Credentials(), from, recipients, raw)
	if errors.Is(err, smtp.ErrUnanswered) {
		return fmt.Errorf("%w: %w", scheduled.ErrInDoubt, err)
	}
	return err
}

// saveSent keeps a copy of a message that went out and returns where it is,
// with a UID of 0 when that is not known. It is out, so what fails is only a
// warning, "" when nothing did.
func (c *Client) saveSent(ctx context.Context, sent compose.Built) (at model.MessageRef, warning string) {
	folder, err := c.ensureRole(ctx, model.RoleSent)
	if err != nil {
		slog.Warn("no Sent folder", "error", err)
		return at, warnNoSentFolder
	}
	uid, err := c.appendUnique(ctx, folder, []string{`\Seen`}, sent.Raw, sent.MessageID)
	if err != nil {
		slog.Warn("copy in Sent not saved", "error", err)
		return at, warnNotSaved
	}
	c.emit(model.EventFolderChanged{Folder: folder})
	return model.MessageRef{Folder: folder, UID: uid}, ""
}

// sendLater checks draft and holds it in the outbox until sendAt. It is
// checked now, so that a message that cannot go out is refused at once and
// not when its time comes.
func (c *Client) sendLater(draft model.Draft, saveCopy bool, sendAt int64) (model.OutboxItem, error) {
	check := draft
	from, _, err := c.envelope(&check)
	if err != nil {
		return model.OutboxItem{}, err
	}
	if err := c.pgpCheck(&draft, from); err != nil {
		return model.OutboxItem{}, err
	}
	for i := range draft.Attachments {
		if a := &draft.Attachments[i]; a.Source == model.SourceUpload {
			if _, _, ok := c.uploads.get(a.ID); !ok {
				return model.OutboxItem{}, expired(a)
			}
		}
	}
	return c.outbox.Hold(draft, saveCopy, sendAt)
}

// deliverHeld sends a message from the outbox; see outbox.Sender.
func (c *Client) deliverHeld(ctx context.Context, draft model.Draft, saveCopy bool) (_ model.SendResult, rescued *model.Draft, _ error) {
	result, err := c.send(ctx, draft, saveCopy)
	if err == nil {
		return result, nil, nil
	}
	saved, failed := c.saveDraft(ctx, draft)
	if failed != nil {
		slog.Warn("unsent message not saved in Drafts", "error", failed)
		return result, nil, err
	}
	return result, &saved, err
}

// sendReceipt sends the read receipt a message asked for and flags it.
func (c *Client) sendReceipt(ctx context.Context, folder string, uid uint32) error {
	m, err := c.message(ctx, folder, uid, reading{})
	if err != nil {
		return err
	}
	if m.ReceiptTo == nil {
		return apperr.NewInvalid("The message did not ask for a read receipt.")
	}
	from, err := c.answersAs(m)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return apperr.From(ctx.Err())
	}
	ctx, done := c.mustFinish(ctx)
	defer done()
	receipt := compose.BuildReceipt(m, from, *m.ReceiptTo)
	if err := c.handOver(ctx, from.Email, []string{m.ReceiptTo.Email}, receipt.Raw); err != nil {
		return err
	}
	return c.inFolder(ctx, twice, folder, func(ctx context.Context, conn *imap.Conn) error {
		return conn.StoreFlags(ctx, []uint32{uid}, []string{"$MDNSent"}, nil)
	})
}

// ---- mailing lists

// unsubscribe leaves the mailing list of a message: in the best way it
// offers, or by method after that failed. The one-click request or the e-mail
// is sent here and remembered for the list; a page to open is handed back to
// the interface.
func (c *Client) unsubscribe(ctx context.Context, folder string, uid uint32, method *model.UnsubscribeMethod, saveCopy bool) (model.UnsubscribeResult, error) {
	fail := func(err error) (model.UnsubscribeResult, error) { return model.UnsubscribeResult{}, err }
	m, err := c.message(ctx, folder, uid, reading{})
	if err != nil {
		return fail(err)
	}
	plans := unsubscribe.Plans(model.Str(m.Unsubscribe), m.UnsubscribePost)
	if m.UnsubscribeInfo == nil || len(plans) == 0 {
		return fail(apperr.NewInvalid("This message does not say how to unsubscribe."))
	}
	plan := plans[0]
	if method != nil {
		i := slices.IndexFunc(plans, func(p unsubscribe.Plan) bool { return p.Method == *method })
		if i < 0 {
			return fail(apperr.NewInvalid("This message does not offer that way to unsubscribe."))
		}
		plan = plans[i]
	}
	result := model.UnsubscribeResult{Method: plan.Method, Target: plan.Target()}
	if plan.Method == model.UnsubscribeBrowser {
		result.URL, result.UnsubscribedAt = &plan.URL, m.UnsubscribeInfo.UnsubscribedAt
		return result, nil
	}

	if ctx.Err() != nil {
		return fail(apperr.From(ctx.Err()))
	}
	ctx, done := c.mustFinish(ctx)
	defer done()
	if plan.Method == model.UnsubscribeOneClick {
		err = netx.PostOneClick(ctx, plan.URL, c.guard)
	} else {
		err = c.mailUnsubscribe(ctx, m, plan, saveCopy)
	}
	if err != nil {
		return fail(err)
	}
	at, err := c.store.MarkUnsubscribed(c.owner, m.UnsubscribeInfo.List, plan.Method)
	if err != nil {
		return fail(err)
	}
	result.UnsubscribedAt = &at
	return result, nil
}

// mailUnsubscribe sends the unsubscribe e-mail: plain text, from the address
// the list writes to. The list's address is not collected for suggestions.
func (c *Client) mailUnsubscribe(ctx context.Context, m *model.Message, plan unsubscribe.Plan, saveCopy bool) error {
	if err := address.Validate(plan.To); err != nil {
		return err
	}
	from, err := c.answersAs(m)
	if err != nil {
		return err
	}
	if err := address.Validate(from.Email); err != nil {
		return err
	}
	draft := model.Draft{From: &from, To: []model.Address{model.NewAddress("", plan.To)}, Subject: plan.Subject, Text: plan.Body}
	built, err := compose.Build(&draft, from, nil, false, nil)
	if err != nil {
		return err
	}
	if err := c.handOver(ctx, from.Email, []string{plan.To}, built.Raw); err != nil {
		return err
	}
	if saveCopy {
		c.saveSent(ctx, built)
	}
	return nil
}

// ---- filters

// filters are the rules and the vacation reply on the ManageSieve server.
func (c *Client) filters(ctx context.Context) (*sieve.State, error) {
	a := c.Account()
	return again(ctx, func() (*sieve.State, error) { return sieve.Load(ctx, &a, c.Credentials()) })
}

func (c *Client) saveFilters(ctx context.Context, filters *sieve.Filters) error {
	if err := filters.Check(); err != nil {
		return err
	}
	a := c.Account()
	_, err := again(ctx, func() (struct{}, error) { return struct{}{}, sieve.Save(ctx, &a, c.Credentials(), filters) })
	return err
}

// again tries work once more when its connection was lost. Each call has a
// ManageSieve connection of its own, and reading or writing the same script
// twice does no harm.
func again[T any](ctx context.Context, work func() (T, error)) (T, error) {
	result, err := work()
	if apperr.IsConnection(err) && ctx.Err() == nil {
		return work()
	}
	return result, err
}
