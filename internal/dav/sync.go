package dav

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/vcard"
)

const (
	// multigetBatch is how many objects are asked for at once.
	multigetBatch = 50
	// fullEvery is how often the window of a calendar is compared whole at
	// least (it moves).
	fullEvery = 24 * time.Hour
	// maxSyncPages of a truncated sync-collection answer (507) are followed.
	maxSyncPages = 20
	// maxContacts read from the store.
	maxContacts = 100_000

	cardExtension = ".vcf"
)

// Sync brings the store and the server together, one collection at a time.
//
// Changes on the server come from sync-collection (RFC 6578) when the
// collection has a sync token, else from comparing ETags (a PROPFIND of the
// address book, a calendar-query of the window), skipped while the sync token
// or getctag is the same as last time. Changed objects are fetched with
// addressbook-multiget and calendar-multiget.
//
// The collection must be in the store (SetDAVCollections) for its marks to be
// kept.
type Sync struct {
	Client *Client
	Store  *store.Store
	Owner  string
}

// key of an object: its absolute address, normalized.
func (s *Sync) key(base *url.URL, href string) (string, error) {
	u, err := s.Client.Resolve(base, href)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// stored is what was kept of a collection, nil when it is new.
func (s *Sync) stored(href string) (*store.CollectionRow, error) {
	rows, err := s.Store.DAVCollections(s.Owner)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rows, func(c store.CollectionRow) bool { return c.Href == href })
	if i < 0 {
		return nil, nil
	}
	return &rows[i], nil
}

// member of a collection.
type member struct {
	key string
	// etag is "" when the server gave none.
	etag string
	// gone: it was removed.
	gone bool
}

// syncReport lists what changed since a sync token, and the new token (nil
// when the server gave none); ok is false when the server does not take the
// token.
func (s *Sync) syncReport(ctx context.Context, coll *Listed, token string) (members []member, next *string, ok bool, err error) {
	at := map[string]int{}
	for range maxSyncPages {
		reply, err := s.Client.send(ctx, "REPORT", coll.URL, depth("0"), syncCollection(token))
		if err != nil {
			return nil, nil, false, err
		}
		switch reply.Status {
		case http.StatusMultiStatus:
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusPreconditionFailed,
			http.StatusUnsupportedMediaType, http.StatusNotImplemented:
			// An expired or unknown token (valid-sync-token), or no support.
			return nil, nil, false, nil
		default:
			return nil, nil, false, reply.StatusError("the changes")
		}
		answer, err := parseMultistatus(reply.Body)
		if err != nil {
			return nil, nil, false, err
		}
		truncated := false
		for _, r := range answer.responses {
			key, err := s.key(reply.URL, r.href)
			if err != nil {
				return nil, nil, false, err
			}
			if key == coll.URL.String() {
				truncated = truncated || r.status == http.StatusInsufficientStorage
				continue
			}
			// Without an ETag it is fetched, to know.
			m := member{key: key, etag: r.etag(), gone: r.status == http.StatusNotFound || r.status == http.StatusGone}
			if !m.gone && m.etag == "" && r.status != 0 && !isOK(r.status) {
				continue
			}
			// The last page that has it counts.
			if i, ok := at[key]; ok {
				members[i] = m
				continue
			}
			at[key] = len(members)
			members = append(members, m)
		}
		if answer.syncToken == "" {
			return members, nil, true, nil
		}
		if token = answer.syncToken; !truncated {
			break
		}
	}
	return members, &token, true, nil
}

// list has the members of a collection: all the cards of an address book, or
// the events in the window of a calendar.
func (s *Sync) list(ctx context.Context, coll *Listed, window window) ([]member, error) {
	method, body, what := "PROPFIND", propfind("d:getetag", "d:resourcetype"), "the address book"
	if coll.Calendar {
		method, what = "REPORT", "the calendar"
		body = calendarQuery(stamp(time.UnixMilli(window.start)), stamp(time.UnixMilli(window.end)))
	}
	reply, err := s.Client.send(ctx, method, coll.URL, depth("1"), body)
	if err != nil {
		return nil, err
	}
	if reply.Status != http.StatusMultiStatus {
		return nil, reply.StatusError(what)
	}
	answer, err := parseMultistatus(reply.Body)
	if err != nil {
		return nil, err
	}
	var members []member
	for _, r := range answer.responses {
		key, err := s.key(reply.URL, r.href)
		if err != nil {
			return nil, err
		}
		if key != coll.URL.String() && !r.isType(nsDAV, "collection") && (r.status == 0 || isOK(r.status)) {
			members = append(members, member{key: key, etag: r.etag()})
		}
	}
	return members, nil
}

// changes are what is different on the server since the stored marks.
type changes struct {
	changed, removed []string
	token, ctag      *string
	// full: from a whole listing.
	full bool
}

// changesOf is nil when nothing changed. known has the ETags in the store.
func (s *Sync) changesOf(
	ctx context.Context, coll *Listed, stored *store.CollectionRow, known map[string]*string, window window, full bool,
) (*changes, error) {
	token, newToken, newCTag := "", model.Str(coll.SyncToken), model.Str(coll.CTag)
	if stored != nil && !full {
		token = model.Str(stored.SyncToken)
		if newToken != "" && token == newToken || newToken == "" && newCTag != "" && model.Str(stored.CTag) == newCTag {
			return nil, nil
		}
	}
	ch := &changes{token: coll.SyncToken, ctag: coll.CTag}
	isNew := func(m member) bool { return m.etag == "" || model.Str(known[m.key]) != m.etag }
	if token != "" && newToken != "" {
		members, next, ok, err := s.syncReport(ctx, coll, token)
		if err != nil {
			return nil, err
		}
		if ok {
			if next != nil {
				ch.token = next
			}
			for _, m := range members {
				if m.gone {
					ch.removed = append(ch.removed, m.key)
				} else if isNew(m) {
					ch.changed = append(ch.changed, m.key)
				}
			}
			return ch, nil
		}
	}
	members, err := s.list(ctx, coll, window)
	if err != nil {
		return nil, err
	}
	ch.full = true
	present := map[string]bool{}
	for _, m := range members {
		present[m.key] = true
		if isNew(m) {
			ch.changed = append(ch.changed, m.key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(known)) {
		if !present[key] {
			ch.removed = append(ch.removed, key)
		}
	}
	return ch, nil
}

// fetched is an object with its text.
type fetched struct {
	key  string
	etag *string
	data string
}

// fetch gets the objects at keys. The ones the server no longer has come back
// in missing.
func (s *Sync) fetch(ctx context.Context, coll *Listed, keys []string) (found []fetched, missing []string, err error) {
	space, name := nsCardDAV, "address-data"
	if coll.Calendar {
		space, name = nsCalDAV, "calendar-data"
	}
	for batch := range slices.Chunk(keys, multigetBatch) {
		var paths []string
		for _, key := range batch {
			if u, err := netx.ParseURL(key); err == nil {
				paths = append(paths, u.EscapedPath())
			}
		}
		reply, err := s.Client.send(ctx, "REPORT", coll.URL, depth("1"), multiget(coll.Calendar, paths))
		if err != nil {
			return nil, nil, err
		}
		if reply.Status != http.StatusMultiStatus {
			return nil, nil, reply.StatusError("the changed items")
		}
		answer, err := parseMultistatus(reply.Body)
		if err != nil {
			return nil, nil, err
		}
		seen := map[string]bool{}
		for _, r := range answer.responses {
			key, err := s.key(reply.URL, r.href)
			if err != nil {
				return nil, nil, err
			}
			if data := r.prop(space, name); data.value() != "" {
				seen[key] = true
				found = append(found, fetched{key, model.Text(r.etag()), data.text})
			}
		}
		for _, key := range batch {
			if !seen[key] {
				missing = append(missing, key)
			}
		}
	}
	return found, missing, nil
}

// ---- contacts --------------------------------------------------------------

// CardReport is what a sync of the contacts did.
type CardReport struct {
	// Changed: contacts or cards did.
	Changed bool
	// Conflicts counts the contacts changed on both sides.
	Conflicts int
}

// Cards syncs the contacts with an address book, both ways. The report is
// also right when it fails halfway.
//
// Every saved contact (not the collected addresses) is a card. The store
// remembers each card's href, ETag, the server's text and the contact's
// fields when both last matched (the snapshot), so a sync knows which side
// changed. Writes are conditional (If-Match, If-None-Match). When both
// changed, the server wins and the local edit is kept as a copy (a new
// contact, uploaded as a new card); a contact deleted here but changed on the
// server comes back; one changed here but deleted there is kept and uploaded
// again. A write refused with 412 (changed meanwhile) runs the round once
// more, which then sees the server's change.
func (s *Sync) Cards(ctx context.Context, book Listed) (CardReport, error) {
	r := cardSync{Sync: s, book: &book}
	for round := range 3 {
		again, err := r.round(ctx, round > 0)
		if err != nil {
			return r.report, err
		}
		if !again {
			break
		}
	}
	return r.report, nil
}

type cardSync struct {
	*Sync
	book   *Listed
	report CardReport
	// unlinked are the contacts that are not cards yet, read once per round;
	// nil before.
	unlinked []unlinked
}

type unlinked struct {
	*model.Contact
	// emails to compare.
	emails []string
}

// round is true when a write was refused because the card changed on the
// server meanwhile (the next round fetches it).
func (s *cardSync) round(ctx context.Context, full bool) (again bool, err error) {
	href := s.book.URL.String()
	cards, err := s.Store.DAVCards(s.Owner)
	if err != nil {
		return false, err
	}
	known := map[string]*string{}
	for _, c := range cards {
		known[c.Href] = c.ETag
	}
	stored, err := s.stored(href)
	if err != nil {
		return false, err
	}
	full = full || stored == nil || stored.SyncToken == nil && stored.CTag == nil
	ch, err := s.changesOf(ctx, s.book, stored, known, window{}, full)
	if err != nil {
		return false, err
	}
	if ch != nil {
		found, missing, err := s.fetch(ctx, s.book, ch.changed)
		if err != nil {
			return false, err
		}
		s.unlinked = nil
		for _, card := range found {
			if err := s.apply(card); err != nil {
				return false, err
			}
		}
		for _, key := range slices.Concat(ch.removed, missing) {
			if err := s.remove(key); err != nil {
				return false, err
			}
		}
		if err := s.Store.SetDAVMarks(s.Owner, href, ch.token, ch.ctag, nil); err != nil {
			return false, err
		}
	}
	return s.push(ctx)
}

// contactOf is a card as a contact LowMail can keep: addresses it cannot send
// to and overlong fields left out; nil when nothing is left.
func contactOf(data string) *model.Contact {
	contacts := vcard.Import(data)
	if len(contacts) == 0 {
		return nil
	}
	c := &contacts[0]
	c.Emails = slices.DeleteFunc(c.Emails, func(e string) bool { return address.Validate(strings.TrimSpace(e)) != nil })
	for _, list := range []*[]string{&c.Emails, &c.Phones, &c.Groups} {
		*list = (*list)[:min(len(*list), 50)]
	}
	c.Name = truncate(c.Name, 500)
	c.Notes = truncate(c.Notes, 20_000)
	if strings.TrimSpace(c.Name) == "" && len(c.Emails) == 0 {
		return nil
	}
	return c
}

// apply brings a card that is new or changed on the server into the contacts.
func (s *cardSync) apply(card fetched) error {
	remote := contactOf(card.data)
	if remote == nil {
		return nil
	}
	linked, err := s.Store.DAVCardByHref(s.Owner, card.key)
	if err != nil {
		return err
	}
	var snapshot string
	if linked != nil {
		if card.etag != nil && model.Str(linked.ETag) == *card.etag {
			return nil
		}
		if local, err := s.Store.Contact(s.Owner, linked.ContactID); err == nil && !local.Collected {
			if fields := vcard.SyncFields(local); fields != linked.Snapshot && fields != vcard.SyncFields(remote) {
				// Changed on both sides: the server's wins, the local edit
				// stays as a copy.
				local.ID = ""
				if _, err := s.Store.SaveContact(s.Owner, *local); err == nil {
					s.report.Conflicts++
				}
			}
		}
		remote.ID = linked.ContactID
	} else {
		same, err := s.samePerson(remote, card.key)
		if err != nil {
			return err
		}
		remote.ID = ""
		if same != nil {
			remote.ID = same.ID
			// The card without what the contact adds, which goes to the
			// server next.
			snapshot = vcard.SyncFields(remote)
			merge(remote, same)
		}
	}
	saved, err := s.Store.SaveContact(s.Owner, *remote)
	if err != nil {
		return err
	}
	if snapshot == "" {
		snapshot = vcard.SyncFields(&saved)
	}
	s.report.Changed = true
	return s.Store.PutDAVCard(s.Owner, &store.CardRow{
		ContactID: saved.ID, Href: card.key, ETag: card.etag, Raw: card.data, Snapshot: snapshot,
	})
}

// samePerson finds a contact that is no card yet and is the one of a new card,
// for the two to be joined; nil when there is none. It has one of the card's
// addresses, or was uploaded as this card and the answer got lost.
func (s *cardSync) samePerson(remote *model.Contact, key string) (*model.Contact, error) {
	if s.unlinked == nil {
		cards, err := s.Store.DAVCards(s.Owner)
		if err != nil {
			return nil, err
		}
		linked := map[string]bool{}
		for _, c := range cards {
			linked[c.ContactID] = true
		}
		contacts, err := s.Store.Contacts(s.Owner, "", false, maxContacts)
		if err != nil {
			return nil, err
		}
		s.unlinked = []unlinked{}
		for i := range contacts {
			if c := &contacts[i]; !linked[c.ID] {
				s.unlinked = append(s.unlinked, unlinked{c, foldAll(c.Emails)})
			}
		}
	}
	uploaded := strings.TrimSuffix(key[strings.LastIndexByte(key, '/')+1:], cardExtension)
	// Several contacts may share an address: the uploaded one goes first, or
	// it could never be uploaded again.
	i := slices.IndexFunc(s.unlinked, func(c unlinked) bool { return c.ID == uploaded })
	if i < 0 {
		emails := foldAll(remote.Emails)
		i = slices.IndexFunc(s.unlinked, func(c unlinked) bool {
			return slices.ContainsFunc(c.emails, func(e string) bool { return slices.Contains(emails, e) })
		})
	}
	if i < 0 {
		return nil, nil
	}
	same := s.unlinked[i].Contact
	s.unlinked = slices.Delete(s.unlinked, i, i+1)
	return same, nil
}

// fold is an address in the form it is compared in.
func fold(email string) string { return netx.LowerASCII(strings.TrimSpace(email)) }

func foldAll(emails []string) []string {
	out := make([]string, len(emails))
	for i, e := range emails {
		out[i] = fold(e)
	}
	return out
}

// merge adds a local contact to the card of the same person: the card's
// fields win; addresses, phones and groups add up.
func merge(card, local *model.Contact) {
	add := func(to *[]string, from []string, form func(string) string) {
		for _, v := range from {
			if !slices.ContainsFunc(*to, func(known string) bool { return form(known) == form(v) }) {
				*to = append(*to, v)
			}
		}
	}
	add(&card.Emails, local.Emails, fold)
	add(&card.Phones, local.Phones, strings.TrimSpace)
	add(&card.Groups, local.Groups, func(g string) string { return g })
	fill := func(to *string, from string) {
		if strings.TrimSpace(*to) == "" {
			*to = from
		}
	}
	fill(&card.Organization, local.Organization)
	fill(&card.JobTitle, local.JobTitle)
	fill(&card.Notes, local.Notes)
	if card.Birthday == nil {
		card.Birthday = local.Birthday
	}
}

// remove takes the contact of a card that is gone from the server.
func (s *cardSync) remove(key string) error {
	card, err := s.Store.DAVCardByHref(s.Owner, key)
	if err != nil || card == nil {
		return err
	}
	if local, err := s.Store.Contact(s.Owner, card.ContactID); err == nil {
		if vcard.SyncFields(local) != card.Snapshot {
			// Changed here, deleted there: kept, and uploaded again.
			s.report.Conflicts++
		} else {
			if err := s.Store.DeleteContacts(s.Owner, []string{card.ContactID}); err != nil {
				return err
			}
			s.report.Changed = true
		}
	}
	return s.Store.DeleteDAVCard(s.Owner, card.ContactID)
}

// push uploads new and changed contacts and deletes the cards of deleted
// ones. One that fails does not keep the others from being sent; the first
// error is returned.
func (s *cardSync) push(ctx context.Context) (again bool, err error) {
	if s.book.ReadOnly {
		// A read-only address book only comes here.
		return false, nil
	}
	rows, err := s.Store.DAVCards(s.Owner)
	if err != nil {
		return false, err
	}
	contacts, err := s.Store.Contacts(s.Owner, "", false, maxContacts)
	if err != nil {
		return false, err
	}
	cards := map[string]*store.CardRow{}
	for i := range rows {
		cards[rows[i].ContactID] = &rows[i]
	}
	var firstError error
	failed := func(err error) {
		if firstError == nil {
			firstError = err
		}
	}
	for i := range contacts {
		c := &contacts[i]
		card := cards[c.ID]
		delete(cards, c.ID)
		fields := vcard.SyncFields(c)
		if card != nil && card.Snapshot == fields {
			continue
		}
		var to *url.URL
		var raw string
		var etag *string
		if card == nil {
			if to, err = netx.JoinURL(s.book.URL, FileName(c.ID)+cardExtension); err != nil {
				return false, apperr.NewInternal("Invalid card address.")
			}
		} else {
			if to, err = s.Client.Resolve(s.book.URL, card.Href); err != nil {
				return false, err
			}
			raw, etag = card.Raw, card.ETag
		}
		body := vcard.WriteCard(raw, c.ID, c)
		reply, err := s.Client.Put(ctx, to, body, etag, card == nil)
		switch {
		case ctx.Err() != nil && err != nil:
			return false, err
		case err != nil:
			failed(err)
		case reply.OK():
			row := &store.CardRow{ContactID: c.ID, Href: to.String(), ETag: s.Client.WrittenETag(ctx, to, reply), Raw: body, Snapshot: fields}
			if err := s.Store.PutDAVCard(s.Owner, row); err != nil {
				return false, err
			}
			s.report.Changed = true
		case reply.Status == http.StatusPreconditionFailed:
			again = true
		case card != nil && isGone(reply):
			// Deleted on the server meanwhile: uploaded again as new.
			if err := s.Store.DeleteDAVCard(s.Owner, c.ID); err != nil {
				return false, err
			}
			again = true
		default:
			failed(reply.StatusError("a contact"))
		}
	}
	// What is left in cards has no contact any more.
	for i := range rows {
		card := &rows[i]
		if cards[card.ContactID] == nil {
			continue
		}
		to, err := s.Client.Resolve(s.book.URL, card.Href)
		if err != nil {
			return false, err
		}
		reply, err := s.Client.Delete(ctx, to, card.ETag)
		switch {
		case ctx.Err() != nil && err != nil:
			return false, err
		case err != nil:
			failed(err)
		case reply.OK() || isGone(reply):
			if err := s.Store.DeleteDAVCard(s.Owner, card.ContactID); err != nil {
				return false, err
			}
			s.report.Changed = true
		case reply.Status == http.StatusPreconditionFailed:
			again = true
		default:
			failed(reply.StatusError("a contact"))
		}
	}
	return again && firstError == nil, firstError
}

func isGone(r *Reply) bool { return r.Status == http.StatusNotFound || r.Status == http.StatusGone }

// ---- calendars -------------------------------------------------------------

// window is the time whose events the store keeps, in milliseconds.
type window struct{ start, end int64 }

// windowAt is from 30 days ago to a year ahead.
func windowAt(now time.Time) window {
	const day = secondsPerDay * 1000
	return window{now.UnixMilli() - 30*day, now.UnixMilli() + 366*day}
}

// Calendar brings the stored events of one calendar up to date; true when any
// changed.
func (s *Sync) Calendar(ctx context.Context, cal Listed, now time.Time) (changed bool, err error) {
	href := cal.URL.String()
	window := windowAt(now)
	known, err := s.Store.DAVEventTags(s.Owner, href)
	if err != nil {
		return false, err
	}
	stored, err := s.stored(href)
	if err != nil {
		return false, err
	}
	full := stored == nil || now.UnixMilli()-stored.FullAt > fullEvery.Milliseconds()
	ch, err := s.changesOf(ctx, &cal, stored, known, window, full)
	if err != nil || ch == nil {
		return false, err
	}
	found, missing, err := s.fetch(ctx, &cal, ch.changed)
	if err != nil {
		return false, err
	}
	gone := slices.Concat(ch.removed, missing)
	for _, object := range found {
		if etag := known[object.key]; etag != nil && model.Str(object.etag) == *etag {
			continue
		}
		row := EventRow(href, object.key, object.etag, object.data)
		if row == nil || row.EndMs <= window.start || row.StartMs >= window.end {
			gone = append(gone, object.key)
			continue
		}
		if err := s.Store.PutDAVEvent(s.Owner, row); err != nil {
			return changed, err
		}
		changed = true
	}
	for _, key := range gone {
		if _, ok := known[key]; ok {
			if err := s.Store.DeleteDAVEvent(s.Owner, key); err != nil {
				return changed, err
			}
			changed = true
		}
	}
	var fullAt *int64
	if ch.full {
		fullAt = model.Ptr(now.UnixMilli())
	}
	return changed, s.Store.SetDAVMarks(s.Owner, href, ch.token, ch.ctag, fullAt)
}
