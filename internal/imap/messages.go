package imap

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/envelope"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/threads"
)

const (
	// listHeaders are the header fields the list needs; the rest of a
	// message stays on the server.
	listHeaders = "DATE FROM TO CC SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES X-PRIORITY IMPORTANCE PRIORITY LIST-UNSUBSCRIBE"
	// threadHeaders are what conversations need of a message.
	threadHeaders = "DATE SUBJECT MESSAGE-ID IN-REPLY-TO REFERENCES"
	// maxChecks is the most messages whose BODYSTRUCTURE one has:attachment
	// search reads.
	maxChecks = 10_000
	// maxRelated is the most Message-IDs one search looks for.
	maxRelated = 20
)

// fetch reads items of the messages in uids, in chunks, and hands what came
// of each message to each. Messages the server does not answer for are left
// out: they no longer exist.
func (c *Conn) fetch(ctx context.Context, uids []uint32, items string, each func(*fetchData)) error {
	for chunk := range slices.Chunk(uids, chunkSize) {
		wanted := make(map[uint32]bool, len(chunk))
		for _, uid := range chunk {
			wanted[uid] = true
		}
		err := c.fetchSet(ctx, uidSet(chunk), items, func(d *fetchData) {
			// Others are news about messages nobody asked for.
			if wanted[d.uid] {
				each(d)
			}
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// fetchSet runs one UID FETCH. A message may come in several responses, one
// of them only because its flags changed meanwhile: each gets them together,
// in the order of the first.
func (c *Conn) fetchSet(ctx context.Context, set, items string, each func(*fetchData)) error {
	messages := map[uint32]*fetchData{}
	var order []*fetchData
	done, err := c.exec(ctx, "UID FETCH "+set+" ("+items+")", func(r response) {
		d, ok := r.(*fetchData)
		if !ok || d.uid == 0 {
			return
		}
		if known := messages[d.uid]; known != nil {
			known.merge(d)
			return
		}
		messages[d.uid] = d
		order = append(order, d)
	})
	if err != nil {
		return err
	}
	// Exchange answers NO when one of the messages is gone, after sending
	// the others: what came counts. A command it did not understand is
	// another matter.
	if done.word == "bad" && len(order) == 0 {
		return rejected(done)
	}
	for _, d := range order {
		each(d)
	}
	return nil
}

func headerItem(fields string) string { return "BODY.PEEK[HEADER.FIELDS (" + fields + ")]" }

// SortedUIDs are the UIDs of the selected folder that match a filter, in
// order.
func (c *Conn) SortedUIDs(ctx context.Context, order model.Sort, filter *model.Filter) ([]uint32, error) {
	return c.queryUIDs(ctx, filter, &order, math.MaxInt)
}

// NewestUIDs are up to limit UIDs that match a filter, newest (highest UID)
// first.
func (c *Conn) NewestUIDs(ctx context.Context, filter *model.Filter, limit int) ([]uint32, error) {
	return c.queryUIDs(ctx, filter, nil, limit)
}

// need is what decides whether a message matches a query with
// has:attachment.
type need uint8

const (
	never need = iota
	always
	// withFiles: it matches if it has files.
	withFiles
	// withoutFiles: it matches if it has none.
	withoutFiles
)

type candidate struct {
	uid  uint32
	need need
}

func (c candidate) dependsOnFiles() bool { return c.need == withFiles || c.need == withoutFiles }

// queryUIDs are up to limit UIDs that match a filter, in order or, without
// one, newest first.
//
// has:attachment (see search.go) is searched twice: once as the content type
// approximation, once as "no message has files". A message both searches
// agree on needs no check; for the others the answer depends on whether it
// really has files, which its BODYSTRUCTURE tells. This is exact for any
// tree (OR, NOT) and needs no UID set in the command. Messages are checked in
// the order of the result, so a limited search stops early; the verdicts are
// kept; at most maxChecks messages without one are looked at per search, and
// past that the content type decides (later searches check further).
func (c *Conn) queryUIDs(ctx context.Context, filter *model.Filter, order *model.Sort, limit int) ([]uint32, error) {
	if filter.Query != nil {
		if err := ValidateQuery(filter.Query); err != nil {
			return nil, err
		}
	}
	literals := c.caps.Has("LITERAL+") || c.caps.Has("LITERAL-")
	approximate, utf8 := buildCriteria(filter, literals, approximateFiles)
	use := findAttachmentUse(filter.Query)
	if !use.nested {
		uids, err := c.orderedUIDs(ctx, order, approximate, utf8)
		if err != nil {
			return nil, err
		}
		if !use.topLevel {
			return uids[:min(len(uids), limit)], nil
		}
		// Required: a message without files never matches.
		candidates := make([]candidate, len(uids))
		for i, uid := range uids {
			candidates[i] = candidate{uid, withFiles}
		}
		return c.checkFiles(ctx, candidates, limit)
	}
	without, _ := buildCriteria(filter, literals, noFiles)
	uids, err := c.orderedUIDs(ctx, order, fmt.Sprintf("OR (%s) (%s)", approximate, without), utf8)
	if err != nil {
		return nil, err
	}
	matchesWith, err := c.searchSet(ctx, approximate, utf8)
	if err != nil {
		return nil, err
	}
	matchesWithout, err := c.searchSet(ctx, without, utf8)
	if err != nil {
		return nil, err
	}
	candidates := make([]candidate, len(uids))
	for i, uid := range uids {
		candidates[i].uid = uid
		switch with, without := matchesWith[uid], matchesWithout[uid]; {
		case with && without:
			candidates[i].need = always
		case with:
			candidates[i].need = withFiles
		case without:
			candidates[i].need = withoutFiles
		}
		// Neither: it changed between the commands.
	}
	return c.checkFiles(ctx, candidates, limit)
}

func (c *Conn) searchSet(ctx context.Context, criteria string, utf8 bool) (map[uint32]bool, error) {
	uids, err := c.search(ctx, criteria, utf8)
	set := make(map[uint32]bool, len(uids))
	for _, uid := range uids {
		set[uid] = true
	}
	return set, err
}

// checkFiles returns the first limit of the candidates that match, reading
// the BODYSTRUCTURE where the answer depends on files.
func (c *Conn) checkFiles(ctx context.Context, candidates []candidate, limit int) ([]uint32, error) {
	var folder string
	var validity uint32
	if c.selected != nil {
		folder, validity = c.selected.Path, c.selected.UIDValidity
	}
	var out []uint32
	checked := 0
	for len(candidates) > 0 && len(out) < limit {
		// The next window: up to chunkSize messages without a verdict.
		files := map[uint32]bool{}
		var unknown []uint32
		end := 0
		for ; end < len(candidates) && len(unknown) < chunkSize; end++ {
			if m := candidates[end]; m.dependsOnFiles() {
				if has, known := c.verdicts.get(folder, validity, m.uid); known {
					files[m.uid] = has
				} else {
					unknown = append(unknown, m.uid)
				}
			}
		}
		attempted := len(unknown) > 0 && checked < maxChecks
		if attempted {
			checked += len(unknown)
			fresh, err := c.readVerdicts(ctx, folder, validity, unknown)
			if err != nil {
				return nil, err
			}
			for uid, has := range fresh {
				files[uid] = has
			}
		}
		for _, m := range candidates[:end] {
			has, known := files[m.uid]
			if len(out) < limit && m.matches(has, known, attempted) {
				out = append(out, m.uid)
			}
		}
		candidates = candidates[end:]
	}
	return out, nil
}

// matches decides with what is known of the message's files. One that was
// looked for and not found was deleted meanwhile; when it was not looked for
// either, the content type decides.
func (c candidate) matches(files, known, attempted bool) bool {
	switch {
	case !c.dependsOnFiles():
		return c.need == always
	case known:
		return files == (c.need == withFiles)
	case attempted:
		return false
	}
	return c.need == withFiles
}

// readVerdicts tells by their BODYSTRUCTURE which of uids have files
// attached, and remembers it.
func (c *Conn) readVerdicts(ctx context.Context, folder string, validity uint32, uids []uint32) (map[uint32]bool, error) {
	files := make(map[uint32]bool, len(uids))
	err := c.fetch(ctx, uids, "UID BODYSTRUCTURE", func(d *fetchData) {
		if d.files != nil {
			files[d.uid] = *d.files
		}
	})
	if err != nil {
		return nil, err
	}
	c.verdicts.put(folder, validity, files)
	return files, nil
}

// orderedUIDs are the UIDs that match, in order or, without one, newest
// first.
func (c *Conn) orderedUIDs(ctx context.Context, order *model.Sort, criteria string, utf8 bool) ([]uint32, error) {
	if order != nil && c.caps.Has("SORT") {
		uids, err := c.sort(ctx, *order, criteria, utf8)
		if !apperr.Is(err, apperr.Server) {
			return uids, err
		}
		// SORT refused: search and order by arrival.
	}
	uids, err := c.search(ctx, criteria, utf8)
	if err != nil {
		return nil, err
	}
	// Without SORT, UIDs follow the order of arrival, which is close to
	// that of the dates.
	slices.Sort(uids)
	if order == nil || order.Descending {
		slices.Reverse(uids)
	}
	return uids, nil
}

func (c *Conn) sort(ctx context.Context, order model.Sort, criteria string, utf8 bool) ([]uint32, error) {
	program := sortKey(order.Field)
	if order.Descending {
		program = "REVERSE " + program
	}
	uids, err := c.sortIn(ctx, "UTF-8", program, criteria)
	if apperr.Is(err, apperr.Server) && !utf8 {
		// Some servers only sort in US-ASCII; plain criteria are fine
		// with it.
		return c.sortIn(ctx, "US-ASCII", program, criteria)
	}
	return uids, err
}

func (c *Conn) sortIn(ctx context.Context, charset, program, criteria string) ([]uint32, error) {
	var uids []uint32
	err := c.run(ctx, "UID SORT ("+program+") "+charset+" "+criteria, func(r response) {
		if some, ok := r.(sortData); ok {
			uids = append(uids, some...)
		}
	})
	if err != nil {
		return nil, err
	}
	return uids, nil
}

func sortKey(field model.SortField) string {
	switch field {
	case model.SortArrival:
		return "ARRIVAL"
	case model.SortFrom:
		return "FROM"
	case model.SortTo:
		return "TO"
	case model.SortSubject:
		return "SUBJECT"
	case model.SortSize:
		return "SIZE"
	}
	return "DATE"
}

// Search are the UIDs of the selected folder that match search keys, written
// as UID SEARCH takes them (see Quote for strings), in the server's order.
func (c *Conn) Search(ctx context.Context, criteria string) ([]uint32, error) {
	var found []uidRange
	err := c.run(ctx, "UID SEARCH "+criteria, func(r response) {
		if some, ok := r.(searchData); ok {
			found = append(found, some...)
		}
	})
	if err != nil {
		return nil, err
	}
	uids, ok := expand(found, maxUIDs)
	if !ok {
		return nil, c.fail(ctx, syntaxError("SEARCH"))
	}
	return uids, nil
}

// search is Search with CHARSET UTF-8 when the keys need it, then without
// for servers that refuse it (UTF-8 inside quotes still works on most).
func (c *Conn) search(ctx context.Context, criteria string, utf8 bool) ([]uint32, error) {
	if utf8 {
		uids, err := c.Search(ctx, "CHARSET UTF-8 "+criteria)
		if !apperr.Is(err, apperr.Server) {
			return uids, err
		}
	}
	return c.Search(ctx, criteria)
}

// AllUIDs is every UID of the selected folder.
func (c *Conn) AllUIDs(ctx context.Context) ([]uint32, error) {
	if c.isEmpty() {
		return nil, nil
	}
	return c.Search(ctx, "ALL")
}

// FetchSummaries are the list rows of messages of the selected folder, whose
// path is folder, in the order given.
func (c *Conn) FetchSummaries(ctx context.Context, folder string, uids []uint32) ([]model.MessageSummary, error) {
	found := make(map[uint32]*model.MessageSummary, len(uids))
	files := make(map[uint32]bool, len(uids))
	items := "UID FLAGS INTERNALDATE RFC822.SIZE BODYSTRUCTURE " + headerItem(listHeaders)
	err := c.fetch(ctx, uids, items, func(d *fetchData) {
		has := d.files != nil && *d.files
		files[d.uid] = has
		summary := envelope.SummaryFromHeaders(d.header, envelope.Fetched{
			Folder: folder, UID: d.uid, Size: d.size, InternalDate: d.arrived, Flags: flagsOf(d.flags), HasAttachments: has,
		})
		found[d.uid] = &summary
	})
	if err != nil {
		return nil, err
	}
	// The paperclips are has:attachment's verdicts too.
	if c.IsSelected(folder) {
		c.verdicts.put(folder, c.selected.UIDValidity, files)
	}
	out := make([]model.MessageSummary, 0, len(found))
	for _, uid := range uids {
		if summary := found[uid]; summary != nil {
			out = append(out, *summary)
			delete(found, uid)
		}
	}
	return out, nil
}

// FetchRaw is a whole message, without marking it read.
func (c *Conn) FetchRaw(ctx context.Context, uid uint32) ([]byte, model.Flags, error) {
	var found *fetchData
	err := c.fetch(ctx, []uint32{uid}, "UID FLAGS BODY.PEEK[]", func(d *fetchData) { found = d })
	if err != nil {
		return nil, model.Flags{}, err
	}
	if found == nil || found.body == nil {
		return nil, model.Flags{}, apperr.NewNotFound("The message no longer exists. It may have been moved or deleted.")
	}
	return found.body, flagsOf(found.flags), nil
}

// MessageHeaders is what FetchHeaders reads of a message.
type MessageHeaders struct {
	UID uint32
	// Flags as the server names them.
	Flags []string
	// Arrived is INTERNALDATE in milliseconds since the epoch, nil when the
	// server gives none.
	Arrived *int64
	// Header has the fields asked for, as in the message.
	Header []byte
}

// HasFlag compares flags without regard to case.
func (m *MessageHeaders) HasFlag(name string) bool {
	return slices.ContainsFunc(m.Flags, func(flag string) bool { return netx.LowerASCII(flag) == netx.LowerASCII(name) })
}

// FetchHeaders reads header fields ("FROM LIST-ID") of messages of the
// selected folder, in the order of the server.
func (c *Conn) FetchHeaders(ctx context.Context, uids []uint32, fields string) ([]MessageHeaders, error) {
	var out []MessageHeaders
	err := c.fetch(ctx, uids, "UID FLAGS INTERNALDATE "+headerItem(fields), collectHeaders(&out))
	return out, err
}

// FetchAllHeaders is FetchHeaders for every message of the selected folder.
func (c *Conn) FetchAllHeaders(ctx context.Context, fields string) ([]MessageHeaders, error) {
	if c.isEmpty() {
		return nil, nil
	}
	var out []MessageHeaders
	err := c.fetchSet(ctx, "1:*", "UID FLAGS INTERNALDATE "+headerItem(fields), collectHeaders(&out))
	return out, err
}

func collectHeaders(out *[]MessageHeaders) func(*fetchData) {
	return func(d *fetchData) {
		*out = append(*out, MessageHeaders{UID: d.uid, Flags: d.flags, Arrived: d.arrived, Header: d.header})
	}
}

// StoreFlags adds and removes flags (\Seen, $Forwarded...).
func (c *Conn) StoreFlags(ctx context.Context, uids []uint32, add, remove []string) error {
	for chunk := range slices.Chunk(uids, chunkSize) {
		set := uidSet(chunk)
		if len(add) > 0 {
			if err := c.store(ctx, set, "+", add); err != nil {
				return err
			}
		}
		if len(remove) > 0 {
			if err := c.store(ctx, set, "-", remove); err != nil {
				return err
			}
		}
	}
	return nil
}

// StoreFlagsAll adds flags to every message of the selected folder.
func (c *Conn) StoreFlagsAll(ctx context.Context, add ...string) error {
	if c.isEmpty() {
		return nil
	}
	return c.store(ctx, "1:*", "+", add)
}

func (c *Conn) store(ctx context.Context, set, sign string, flags []string) error {
	return c.run(ctx, "UID STORE "+set+" "+sign+"FLAGS.SILENT ("+strings.Join(flags, " ")+")", nil)
}

// CopyUIDs copies messages of the selected folder and returns the UIDs the
// copies got, when the server tells them (UIDPLUS).
func (c *Conn) CopyUIDs(ctx context.Context, uids []uint32, dest string) ([]uint32, error) {
	return c.transfer(ctx, "COPY", uids, dest)
}

func (c *Conn) transfer(ctx context.Context, command string, uids []uint32, dest string) ([]uint32, error) {
	var created []uint32
	for chunk := range slices.Chunk(uids, chunkSize) {
		err := c.run(ctx, "UID "+command+" "+uidSet(chunk)+" "+Quote(dest), func(r response) {
			// MOVE sends the code before its end, COPY with it.
			if d, ok := r.(*statusData); ok && d.code.name == "COPYUID" {
				_, some := d.code.uids(len(chunk))
				created = append(created, some...)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return created, nil
}

// MoveUIDs moves messages of the selected folder and returns their UIDs in
// dest, when known.
func (c *Conn) MoveUIDs(ctx context.Context, uids []uint32, dest string) ([]uint32, error) {
	if c.caps.Has("MOVE") {
		return c.transfer(ctx, "MOVE", uids, dest)
	}
	created, err := c.CopyUIDs(ctx, uids, dest)
	if err != nil {
		return nil, err
	}
	return created, c.DeleteUIDs(ctx, uids)
}

// DeleteUIDs removes messages of the selected folder for good.
func (c *Conn) DeleteUIDs(ctx context.Context, uids []uint32) error {
	if err := c.StoreFlags(ctx, uids, []string{`\Deleted`}, nil); err != nil {
		return err
	}
	if !c.caps.Has("UIDPLUS") {
		return c.expungeOnly(ctx, uids)
	}
	for chunk := range slices.Chunk(uids, chunkSize) {
		if err := c.run(ctx, "UID EXPUNGE "+uidSet(chunk), nil); err != nil {
			return err
		}
	}
	return nil
}

// expungeOnly removes messages flagged \Deleted on servers without UIDPLUS.
// Their EXPUNGE removes every such message: those another client flagged
// must survive, so they lose the flag meanwhile.
func (c *Conn) expungeOnly(ctx context.Context, uids []uint32) error {
	deleted, err := c.Search(ctx, "DELETED")
	if err != nil {
		return err
	}
	ours := make(map[uint32]bool, len(uids))
	for _, uid := range uids {
		ours[uid] = true
	}
	others := slices.DeleteFunc(deleted, func(uid uint32) bool { return ours[uid] })
	flag := []string{`\Deleted`}
	if err := c.StoreFlags(ctx, others, nil, flag); err != nil {
		return err
	}
	err = c.run(ctx, "EXPUNGE", nil)
	_ = c.StoreFlags(ctx, others, flag, nil)
	return err
}

// DeleteAll empties the selected folder.
func (c *Conn) DeleteAll(ctx context.Context) error {
	if c.isEmpty() {
		return nil
	}
	if err := c.StoreFlagsAll(ctx, `\Deleted`); err != nil {
		return err
	}
	return c.run(ctx, "EXPUNGE", nil)
}

// unselect leaves the selected folder without expunging it, as CLOSE would.
func (c *Conn) unselect(ctx context.Context) error {
	if c.selected == nil {
		return nil
	}
	c.selected = nil
	command := "UNSELECT"
	if !c.caps.Has("UNSELECT") {
		// Selecting another folder deselects without expunging.
		command = "EXAMINE INBOX"
	}
	return ignoreRefusal(c.run(ctx, command, nil))
}

// messageID writes a Message-ID as a search string, in angle brackets
// whether it has them or not.
func messageID(id string) string { return astring("<"+strings.Trim(id, "<>")+">", false) }

// RelatedUIDs are the messages of the selected folder with one of ids as
// their Message-ID or among their References (one conversation). It looks
// for the first twenty ids.
func (c *Conn) RelatedUIDs(ctx context.Context, ids []string) ([]uint32, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	criteria := ""
	for _, id := range ids[:min(len(ids), maxRelated)] {
		id = messageID(id)
		key := "OR HEADER Message-ID " + id + " HEADER References " + id
		if criteria == "" {
			criteria = key
		} else {
			// OR is binary: OR (OR a b) (c).
			criteria = "OR (" + criteria + ") (" + key + ")"
		}
	}
	return c.Search(ctx, "UNDELETED ("+criteria+")")
}

// FindByMessageID is the newest message with a Message-ID in the selected
// folder.
func (c *Conn) FindByMessageID(ctx context.Context, id string) (uid uint32, found bool, err error) {
	uids, err := c.Search(ctx, "HEADER Message-ID "+messageID(id))
	if err != nil || len(uids) == 0 {
		return 0, false, err
	}
	return slices.Max(uids), true, nil
}

// ThreadLinks is what threading needs of messages (ids, subject, date), by
// UID.
func (c *Conn) ThreadLinks(ctx context.Context, uids []uint32) (map[uint32]threads.Links, error) {
	out := make(map[uint32]threads.Links, len(uids))
	err := c.fetch(ctx, uids, "UID INTERNALDATE "+headerItem(threadHeaders), func(d *fetchData) {
		summary := envelope.SummaryFromHeaders(d.header, envelope.Fetched{UID: d.uid, InternalDate: d.arrived})
		out[d.uid] = threads.LinksOf(&summary)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ThreadReferences asks the server for the threads of the selected folder
// (THREAD=REFERENCES, RFC 5256): the UIDs of each.
func (c *Conn) ThreadReferences(ctx context.Context) ([][]uint32, error) {
	var answer *threadData
	err := c.run(ctx, "UID THREAD REFERENCES UTF-8 ALL", func(r response) {
		if d, ok := r.(threadData); ok {
			answer = &d
		}
	})
	switch {
	case err != nil:
		return nil, err
	case answer == nil:
		return nil, apperr.NewServer("The server sent no thread list.")
	}
	list, ok := threads.ParseThreadResponse(string(*answer))
	if !ok {
		return nil, apperr.NewServer("The server's thread list is not valid.")
	}
	return list, nil
}

// Quota is the account's storage; nil when the server does not tell.
func (c *Conn) Quota(ctx context.Context) (*model.Quota, error) {
	if !c.caps.Has("QUOTA") {
		return nil, nil
	}
	var quota *model.Quota
	_, err := c.exec(ctx, `GETQUOTAROOT "INBOX"`, func(r response) {
		if d, ok := r.(quotaData); ok && quota == nil {
			quota = &model.Quota{Used: kilobytes(d.used), Limit: kilobytes(d.limit)}
		}
	})
	return quota, err
}

func kilobytes(n uint64) uint64 { return min(n, math.MaxUint64/1024) * 1024 }
