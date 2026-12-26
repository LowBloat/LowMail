// Package trust judges who vouches for a message, for the reading pane:
// Authentication-Results (RFC 8601), spoofed display names and lookalike
// domains, links whose text names another site, and known trackers.
//
// Which Authentication-Results are trusted: a receiving server adds its
// header on top of the message and should remove copies carrying its own
// authserv-id that arrived with it (RFC 8601 section 5), so anything below
// may have been written by the sender. LowMail therefore looks only at the
// topmost header. It is the receiving server's when its authserv-id belongs
// to the account's own organisation (the same registrable domain as the
// account's e-mail address or IMAP host: mx.example.com for
// ana@example.com), when it is the message's only header (single-server
// setups often name themselves with a bare host name), or when it has no
// authserv-id at all (Microsoft 365 writes none). Results are then read from
// that header and from the headers right below it carrying exactly the same
// authserv-id (a server may add one per check), stopping at the first header
// with another id: nothing under it is read, not even a copy of the same id
// further down, nor a sibling id in the same organisation. An id-less
// topmost header is used alone. In every other case nothing is trusted and
// no badge is shown.
//
// Registrable domains are approximated without the Public Suffix List, see
// address.RegistrableDomain.
package trust

import (
	"strings"
	"unicode"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/model"
)

// Context is what the engine knows about the reader, for judging a message.
type Context struct {
	// AccountDomains are the account's own (e-mail domain, IMAP host):
	// authserv-ids under them are the receiving server.
	AccountDomains []string
	// KnownDomains are the domains the reader knows: their own, identities,
	// contacts and the people they have written to. Lookalikes of these are
	// reported.
	KnownDomains []string
}

// Sender holds the parts of a message the sender checks look at.
type Sender struct {
	// From is nil when the message names no author.
	From    *model.Address
	ReplyTo []model.Address
	// AuthResults are the raw Authentication-Results values, top to bottom.
	AuthResults []string
	// ListDomains are the domains of the mailing list the message came
	// through, see the function of the same name.
	ListDomains []string
}

// Assess does the header checks (authentication, spoofing, Reply-To). Link
// and tracker counts come from the sanitizer and are filled in by the caller.
func Assess(sender Sender, ctx Context) model.Trust {
	fromDomain := ""
	if sender.From != nil {
		fromDomain, _ = address.DomainOf(sender.From.Email)
	}
	auth := authSummary(sender.AuthResults, ctx.AccountDomains, fromDomain)
	var warnings []model.TrustWarning
	if auth != nil && auth.Verdict == model.VerdictFail {
		warnings = append(warnings, model.TrustWarning{Kind: model.WarnNotAuthenticated})
	}
	senderWarnings, replyTo := senderSignals(sender.From, sender.ReplyTo, sender.ListDomains, ctx.KnownDomains)
	// A domain that imitates another, or a name showing someone else's
	// address, may well authenticate as itself; "Sender verified" next to
	// that warning would read as a vouch for whom it pretends to be.
	if auth != nil && auth.Verdict == model.VerdictPass && len(senderWarnings) > 0 {
		auth.Verdict = model.VerdictPartial
	}
	return model.Trust{Auth: auth, Warnings: append(warnings, senderWarnings...), ReplyToDomain: replyTo}
}

// addressesIn finds the e-mail addresses written inside a text (a display
// name).
func addressesIn(text string) []string {
	var found []string
	for word := range strings.FieldsFuncSeq(text, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`<>()[]"',;:`, r) }) {
		word = strings.ToLower(strings.Trim(word, "."))
		local, domain, _ := strings.Cut(word, "@")
		if local != "" && strings.Contains(domain, ".") && domain[0] != '.' && !strings.Contains(domain, "@") {
			found = append(found, word)
		}
	}
	return found
}

// ListDomains are the domains a mailing list names in its List-Id
// (<list.example.org>, the id is a dotted name under the list's domain) and
// List-Post (<mailto:list@example.org>) headers; empty when absent.
func ListDomains(listID, listPost string) []string {
	var domains []string
	if open := strings.LastIndexByte(listID, '<'); open >= 0 {
		listID, _, _ = strings.Cut(listID[open+1:], ">")
	}
	id := strings.ToLower(strings.TrimRight(strings.TrimSpace(listID), "."))
	if strings.Contains(id, ".") && !strings.ContainsFunc(id, unicode.IsSpace) {
		domains = append(domains, id)
	}
	for target := range strings.SplitSeq(listPost, ",") {
		target, _, _ = strings.Cut(strings.TrimLeft(strings.TrimSpace(target), "<"), ">")
		target = strings.TrimSpace(target)
		const mailto = "mailto:"
		if len(target) < len(mailto) || !strings.EqualFold(target[:len(mailto)], mailto) {
			continue
		}
		email, _, _ := strings.Cut(target[len(mailto):], "?")
		if domain, ok := address.DomainOf(email); ok {
			domains = append(domains, domain)
		}
	}
	return domains
}

// senderSignals gives the display-name and lookalike warnings, and the
// Reply-To domain when it differs from the sender's.
func senderSignals(from *model.Address, replyTo []model.Address, listDomains, knownDomains []string) (warnings []model.TrustWarning, replyToDomain *string) {
	if from == nil {
		return nil, nil
	}
	email := strings.ToLower(strings.TrimSpace(from.Email))
	fromDomain, hasDomain := address.DomainOf(email)
	fromOrg := address.RegistrableDomain(fromDomain)

	// `"support@bank.example" <someone@elsewhere.example>`. Mailing lists
	// that rewrite the sender to the list's own address write
	// `alice@example.com via List`; that is only accepted when the From
	// address really is in the list's domain.
	if from.Name != nil && !rewrittenByList(*from.Name, fromOrg, listDomains) {
		for _, shown := range addressesIn(*from.Name) {
			domain, _ := address.DomainOf(shown)
			if shown != email && address.RegistrableDomain(domain) != fromOrg {
				warnings = append(warnings, model.TrustWarning{Kind: model.WarnDisplayNameAddress, Shown: shown, Actual: from.Email})
				break
			}
		}
	}
	if !hasDomain {
		return warnings, nil
	}
	if imitates, ok := lookalike(fromDomain, registrableSet(knownDomains)); ok {
		warnings = append(warnings, model.TrustWarning{Kind: model.WarnLookalike, Domain: fromDomain, Imitates: imitates})
	}
	for _, reply := range replyTo {
		if domain, ok := address.DomainOf(reply.Email); ok && address.RegistrableDomain(domain) != fromOrg {
			return warnings, &domain
		}
	}
	return warnings, nil
}

func rewrittenByList(name, fromOrg string, listDomains []string) bool {
	if fromOrg == "" || !strings.Contains(strings.ToLower(name), " via ") {
		return false
	}
	for _, domain := range listDomains {
		if address.RegistrableDomain(domain) == fromOrg {
			return true
		}
	}
	return false
}
