package service

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/envelope"
	"github.com/LowBloat/LowMail/internal/imap"
	"github.com/LowBloat/LowMail/internal/mailparse"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
)

// The screener (opt-in): new inbox mail from people the user has never dealt
// with waits in a "Screener" folder until the user allows the sender (their
// mail goes to the inbox, and later mail stays there) or blocks them (their
// mail goes to Junk, and later mail too). Mail is only ever moved, never
// deleted.
//
// It runs where new mail is noticed: watch screens the messages it sees
// arrive, and when it starts (sign-in, reconnection) the ones that arrived
// since the last screened UID, kept per account with the inbox's UIDVALIDITY
// (a new one starts over from the next message). So the web server screens
// while a session of the user exists and catches up at the next sign-in, and
// the desktop app while it runs.
//
// Known senders stay in the inbox: the account's own addresses and
// identities, contacts and the people the user wrote to (collected
// addresses), allowed senders, everyone who had mail in the inbox when the
// screener was turned on, mailing lists (List-Id, List-Post, Precedence:
// list) and replies to the user's own messages (an id of In-Reply-To or
// References found in Sent). Messages without a sender address stay too.
// Blocked senders go to Junk even with the screener off.
//
// Only delivered mail is screened: messages marked "Not junk", and ones that
// arrived at the server well before the last screening (moved into the inbox
// from another folder or client, which keeps the date), stay.

// The keys of the screener in the store: its settings and lists, and the
// senders known when it was turned on.
const (
	screenerKey      = "screener"
	screenerKnownKey = "screenerKnown"
)

const (
	// screenerName is the folder created for screened mail.
	screenerName = "Screener"
	// maxScreened is how many messages of the Screener folder are listed, the
	// newest ones, and maxPerSender how many of them each sender shows.
	maxScreened  = 2000
	maxPerSender = 10
	// screenerFields are the header fields the rule reads.
	screenerFields = "FROM LIST-ID LIST-POST PRECEDENCE IN-REPLY-TO REFERENCES"
	// movedMargin: messages that reached the server this long before the last
	// screening were put in the inbox by someone (moved back from the Screener
	// or Junk, filed from another folder) rather than delivered. The margin
	// covers clocks that disagree.
	movedMargin = time.Hour
)

// screenerState is what the store has of the screener.
type screenerState struct {
	Enabled bool             `json:"enabled"`
	Folder  *string          `json:"folder"`
	Allowed []screenedSender `json:"allowed"`
	Blocked []screenedSender `json:"blocked"`
	// Mark is the inbox's UIDVALIDITY and the first UID not screened yet; only
	// kept while the screener does something.
	Mark *[2]uint32 `json:"mark"`
	// ScreenedAt is when the mark last moved, in milliseconds.
	ScreenedAt *int64 `json:"screenedAt"`
}

// active: there is something to do with new mail, screening or blocked
// senders.
func (s *screenerState) active() bool { return s.Enabled || len(s.Blocked) > 0 }

// forget takes a sender, in lower case, off both lists. When nothing is left
// to do the mark goes, so a later start begins with the next message instead
// of sweeping what came meanwhile.
func (s *screenerState) forget(email string) {
	same := func(other screenedSender) bool { return netx.LowerASCII(other.Email) == email }
	s.Allowed = slices.DeleteFunc(s.Allowed, same)
	s.Blocked = slices.DeleteFunc(s.Blocked, same)
	if !s.active() {
		s.Mark = nil
	}
}

// screenedSender is an allowed or blocked sender.
type screenedSender struct {
	Email string  `json:"email"`
	Name  *string `json:"name,omitzero"`
	// At is when, in milliseconds since the epoch.
	At int64 `json:"at"`
}

// screenerSettings is what the interface shows of the screener.
type screenerSettings struct {
	Enabled bool `json:"enabled"`
	// Folder is the Screener folder, once created.
	Folder  *string          `json:"folder"`
	Allowed []screenedSender `json:"allowed"`
	Blocked []screenedSender `json:"blocked"`
}

// senderGroup is the messages of one sender that wait in the Screener folder.
type senderGroup struct {
	Sender model.Address `json:"sender"`
	Count  uint32        `json:"count"`
	Unread uint32        `json:"unread"`
	// Latest is the date of the newest message.
	Latest int64 `json:"latest"`
	// Messages are the newest ones.
	Messages []model.MessageSummary `json:"messages"`
}

// screenerDecision is what allowing or blocking a sender did: where their
// messages went, for undo.
type screenerDecision struct {
	Email string `json:"email"`
	Moved *moved `json:"moved"`
}

// verdict is what happens to a new message.
type verdict int

const (
	keepInInbox verdict = iota
	toScreener
	toJunk
)

// senderFacts is what is known about a new message and its sender.
type senderFacts struct {
	// sender is the address, in lower case; "" when there is none.
	sender  string
	blocked bool
	// known: an own address, a contact, collected, allowed, or in the inbox
	// when the screener was turned on.
	known bool
	// list: it came through a mailing list.
	list bool
	// replyToMine: it answers one of the user's messages.
	replyToMine bool
}

// decide is the screener's rule.
func (f senderFacts) decide(enabled bool) verdict {
	switch {
	case f.sender == "":
		return keepInInbox
	case f.blocked:
		return toJunk
	case !enabled || f.known || f.list || f.replyToMine:
		return keepInInbox
	}
	return toScreener
}

// arrival is a message that showed up in the inbox, as the screener reads it.
type arrival struct {
	uid uint32
	// from is the sender; nil without an address.
	from *model.Address
	list bool
	// refs are the messages it answers.
	refs []string
	// at is when it reached the server, in milliseconds; nil when the server
	// does not tell.
	at *int64
	// notJunk: the user said so.
	notJunk bool
}

func readArrival(m *imap.MessageHeaders) arrival {
	a := arrival{uid: m.UID, at: m.Arrived, notJunk: m.HasFlag("$NotJunk") || m.HasFlag("NotJunk")}
	parsed, ok := mailparse.ParseHeaders(m.Header)
	if !ok {
		return a
	}
	headers := parsed.Headers()
	if from := envelope.Addresses(headers.From()); len(from) > 0 {
		a.from = &from[0]
	}
	precedence, _ := envelope.RawHeader(headers, "Precedence")
	a.list = headers.Has("List-Id") || headers.Has("List-Post") || netx.LowerASCII(precedence) == "list"
	for _, id := range slices.Concat(headers.InReplyTo(), headers.References()) {
		if id = strings.Trim(id, "<>"); id != "" {
			a.refs = append(a.refs, id)
		}
	}
	a.refs = slices.Compact(a.refs)
	return a
}

// placedByUser reports a message that somebody moved into the inbox, or
// marked "Not junk", rather than one delivered since screenedAt.
func (a *arrival) placedByUser(screenedAt *int64) bool {
	return a.notJunk || a.at != nil && screenedAt != nil && *a.at < *screenedAt-movedMargin.Milliseconds()
}

// senderAddress is an address that the user allows or blocks, in lower case.
func senderAddress(email string) (string, error) {
	email = netx.LowerASCII(strings.TrimSpace(email))
	if !strings.Contains(email, "@") {
		return "", apperr.NewInvalid("Invalid e-mail address.")
	}
	return email, nil
}

func (c *Client) screenerState() *screenerState {
	state, _, _ := c.store.Value[screenerState](c.owner, screenerKey)
	return &state
}

func (c *Client) updateScreener(change func(s *screenerState)) error {
	return c.store.UpdateValue(c.owner, screenerKey, func(s *screenerState) error {
		change(s)
		return nil
	})
}

func (c *Client) screenerSettings() screenerSettings {
	s := c.screenerState()
	return screenerSettings{Enabled: s.Enabled, Folder: s.Folder, Allowed: s.Allowed, Blocked: s.Blocked}
}

// setScreener turns screening on or off.
func (c *Client) setScreener(ctx context.Context, enabled bool) (screenerSettings, error) {
	var err error
	if enabled {
		err = c.startScreener(ctx)
	} else {
		err = c.updateScreener(func(s *screenerState) {
			s.Enabled = false
			if !s.active() {
				s.Mark = nil
			}
		})
	}
	if err != nil {
		return screenerSettings{}, err
	}
	return c.screenerSettings(), nil
}

// startScreener remembers everyone who has mail in the inbox (so the inbox is
// never swept) and creates the Screener folder; new mail is screened from then
// on.
func (c *Client) startScreener(ctx context.Context) error {
	mark, senders, err := c.inboxSenders(ctx)
	if err != nil {
		return err
	}
	err = c.store.UpdateValue(c.owner, screenerKnownKey, func(known *[]string) error {
		for _, email := range *known {
			senders[email] = true
		}
		*known = slices.Sorted(maps.Keys(senders))
		return nil
	})
	if err != nil {
		return err
	}
	folder, err := c.screenerFolder(ctx)
	if err != nil {
		return err
	}
	return c.updateScreener(func(s *screenerState) {
		s.Enabled, s.Folder, s.Mark, s.ScreenedAt = true, &folder, &mark, new(nowMS())
	})
}

// screenerForget takes a sender off the allowed and blocked lists.
func (c *Client) screenerForget(email string) (screenerSettings, error) {
	email, err := senderAddress(email)
	if err != nil {
		return screenerSettings{}, err
	}
	if err := c.updateScreener(func(s *screenerState) { s.forget(email) }); err != nil {
		return screenerSettings{}, err
	}
	return c.screenerSettings(), nil
}

// inboxSenders are the senders of every inbox message, in lower case, and the
// mark after the newest one. Not every server gives UIDNEXT, and a connection
// that had the inbox selected knows an old one.
func (c *Client) inboxSenders(ctx context.Context) (mark [2]uint32, senders map[string]bool, err error) {
	type content struct {
		mark     [2]uint32
		messages []imap.MessageHeaders
	}
	found, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (content, error) {
		sel, err := conn.Select(ctx, inbox)
		if err != nil {
			return content{}, err
		}
		messages, err := conn.FetchAllHeaders(ctx, "FROM")
		return content{[2]uint32{sel.UIDValidity, sel.UIDNext}, messages}, err
	})
	if err != nil {
		return mark, nil, err
	}
	mark, senders = found.mark, map[string]bool{}
	mark[1] = max(mark[1], 1)
	for i := range found.messages {
		m := &found.messages[i]
		mark[1] = max(mark[1], m.UID+1)
		if from := readArrival(m).from; from != nil {
			senders[netx.LowerASCII(from.Email)] = true
		}
	}
	return mark, senders, nil
}

// folderExists reports whether path is in the folder list as last seen.
func (c *Client) folderExists(path string) bool {
	list := c.folders.Load()
	if list == nil {
		return false
	}
	_, ok := list.Get(path)
	return ok
}

// existingScreenerFolder is the Screener folder; "" when it was never created
// or is gone.
func (c *Client) existingScreenerFolder(ctx context.Context) (string, error) {
	path := model.Str(c.screenerState().Folder)
	if path == "" || c.folderExists(path) {
		return path, nil
	}
	if _, err := c.listFolders(ctx, false); err != nil {
		return "", err
	}
	if !c.folderExists(path) {
		return "", nil
	}
	return path, nil
}

// screenerFolder is the Screener folder, created when it is missing.
func (c *Client) screenerFolder(ctx context.Context) (string, error) {
	path, err := c.existingScreenerFolder(ctx)
	if err != nil || path != "" {
		return path, err
	}
	if _, err := c.listFolders(ctx, false); err != nil {
		return "", err
	}
	list, err := c.folderList(ctx)
	if err != nil {
		return "", err
	}
	if path, err = imap.ChildPath(list, "", screenerName); err != nil {
		return "", err
	}
	if _, there := list.Get(path); !there {
		if path, err = c.createFolder(ctx, nil, screenerName); err != nil {
			return "", err
		}
		if _, err := c.listFolders(ctx, false); err != nil {
			return "", err
		}
	}
	return path, c.updateScreener(func(s *screenerState) { s.Folder = &path })
}

// inSent reports whether one of ids is in Sent, as the id of a message or
// among its References. When the connection is lost, nobody can say.
func (c *Client) inSent(ctx context.Context, ids []string) (bool, error) {
	sent, ok, err := c.rolePath(ctx, model.RoleSent)
	if err == nil && ok {
		ok, err = c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) (bool, error) {
			sel, err := conn.Select(ctx, sent)
			if err != nil || sel.Exists == 0 {
				return false, err
			}
			uids, err := conn.RelatedUIDs(ctx, ids)
			return len(uids) > 0, err
		})
	}
	if apperr.IsConnection(err) {
		return false, err
	}
	return ok && err == nil, nil
}

func (c *Client) inContacts(email string) bool {
	contacts, _ := c.store.Contacts(c.owner, email, true, 50)
	return slices.ContainsFunc(contacts, func(contact model.Contact) bool {
		return slices.ContainsFunc(contact.Emails, func(e string) bool {
			return netx.LowerASCII(strings.TrimSpace(e)) == email
		})
	})
}

// screen decides about new inbox messages and moves those that do not stay;
// gone are the ones moved, also when there is an error.
func (c *Client) screen(ctx context.Context, state *screenerState, uids []uint32) (gone []uint32, err error) {
	found, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]imap.MessageHeaders, error) {
		if _, err := conn.Select(ctx, inbox); err != nil {
			return nil, err
		}
		return conn.FetchHeaders(ctx, uids, screenerFields)
	})
	if err != nil {
		return nil, err
	}
	known, blocked := c.myAddresses(), map[string]bool{}
	for _, s := range state.Allowed {
		known[netx.LowerASCII(s.Email)] = true
	}
	for _, s := range state.Blocked {
		blocked[netx.LowerASCII(s.Email)] = true
	}
	if state.Enabled {
		senders, _, err := c.store.Value[[]string](c.owner, screenerKnownKey)
		if err != nil {
			return nil, err
		}
		for _, email := range senders {
			known[email] = true
		}
	}

	var screened, junk []uint32
	for i := range found {
		a := readArrival(&found[i])
		if a.placedByUser(state.ScreenedAt) {
			continue
		}
		facts := senderFacts{list: a.list}
		if a.from != nil {
			facts.sender = netx.LowerASCII(a.from.Email)
			if !known[facts.sender] && c.inContacts(facts.sender) {
				known[facts.sender] = true
			}
			facts.blocked, facts.known = blocked[facts.sender], known[facts.sender]
		}
		what := facts.decide(state.Enabled)
		if what == toScreener && len(a.refs) > 0 {
			if facts.replyToMine, err = c.inSent(ctx, a.refs); err != nil {
				return nil, err
			}
			what = facts.decide(state.Enabled)
		}
		switch what {
		case toScreener:
			screened = append(screened, a.uid)
		case toJunk:
			junk = append(junk, a.uid)
		}
	}

	if len(screened)+len(junk) == 0 || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// A move cut in half, on a server that has to copy and delete, leaves the
	// message in both folders, and it would be moved again next time.
	ctx, done := c.mustFinish(ctx)
	defer done()
	if len(screened) > 0 {
		folder, err := c.screenerFolder(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := c.moveMessages(ctx, inbox, screened, folder); err != nil {
			return nil, err
		}
		gone = screened
	}
	if len(junk) > 0 {
		if _, err := c.junk(ctx, inbox, junk, true); err != nil {
			return gone, err
		}
		gone = append(gone, junk...)
	}
	return gone, nil
}

// advanceMark records that the inbox is screened up to the UID before next.
func (c *Client) advanceMark(validity, next uint32) {
	err := c.updateScreener(func(s *screenerState) {
		if !s.active() {
			s.Mark = nil
			return
		}
		if s.Mark != nil && s.Mark[0] == validity {
			next = max(next, s.Mark[1])
		}
		s.Mark, s.ScreenedAt = &[2]uint32{validity, next}, new(nowMS())
	})
	if err != nil {
		slog.Warn("screener: the mark was not kept", "error", err)
	}
}

// screenArrived screens messages that the watcher saw arrive in the inbox and
// returns those it moved out. After an error the others stay where they are.
func (c *Client) screenArrived(ctx context.Context, validity uint32, uids []uint32) (gone []uint32) {
	state := c.screenerState()
	if len(uids) == 0 || !state.active() {
		return nil
	}
	gone, err := c.screen(ctx, state, uids)
	if err != nil {
		screenerFailed(ctx, "new mail not screened", err)
		return gone
	}
	c.advanceMark(validity, slices.Max(uids)+1)
	return gone
}

// screenSinceMark screens what arrived in the inbox since the last message
// screened, when the watcher (re)connects. The first time, or when the inbox
// has a new UIDVALIDITY, it starts from the next message; also from a mark of
// 0, which earlier versions kept when the server gave no UIDNEXT.
func (c *Client) screenSinceMark(ctx context.Context, validity, uidNext uint32) {
	state := c.screenerState()
	if !state.active() {
		return
	}
	if state.Mark == nil || state.Mark[0] != validity || state.Mark[1] == 0 {
		c.advanceMark(validity, uidNext)
		return
	}
	from := state.Mark[1]
	if from >= uidNext {
		return
	}
	uids, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]uint32, error) {
		if _, err := conn.Select(ctx, inbox); err != nil {
			return nil, err
		}
		return conn.Search(ctx, fmt.Sprintf("UID %d:*", from))
	})
	if err != nil {
		screenerFailed(ctx, "inbox not searched", err)
		return
	}
	// The newest message always matches n:*, even below n.
	uids = slices.DeleteFunc(uids, func(uid uint32) bool { return uid < from })
	next := uidNext
	if len(uids) > 0 {
		if _, err := c.screen(ctx, state, uids); err != nil {
			screenerFailed(ctx, "mail that arrived meanwhile not screened", err)
			return
		}
		next = max(next, slices.Max(uids)+1)
	}
	c.advanceMark(validity, next)
}

// screenerFailed logs why mail was left alone, unless the client is closing.
func screenerFailed(ctx context.Context, what string, err error) {
	if ctx.Err() == nil {
		e := apperr.From(err)
		slog.Warn("screener: "+what, "error", cmp.Or(e.Detail, e.Message))
	}
}

// screenerList is the messages waiting in the Screener folder, by sender, the
// newest first.
func (c *Client) screenerList(ctx context.Context) ([]*senderGroup, error) {
	folder, err := c.existingScreenerFolder(ctx)
	if err != nil || folder == "" {
		return nil, err
	}
	items, err := c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
		if _, err := conn.Select(ctx, folder); err != nil {
			return nil, err
		}
		uids, err := conn.NewestUIDs(ctx, &model.Filter{}, maxScreened)
		if err != nil {
			return nil, err
		}
		return conn.FetchSummaries(ctx, folder, uids)
	})
	if err != nil {
		return nil, err
	}
	return groupBySender(items), nil
}

func groupBySender(items []model.MessageSummary) []*senderGroup {
	var groups []*senderGroup
	bySender := map[string]*senderGroup{}
	for _, m := range items {
		if len(m.From) == 0 {
			continue
		}
		from := m.From[0]
		key := netx.LowerASCII(from.Email)
		g := bySender[key]
		if g == nil {
			g = &senderGroup{Sender: from, Latest: m.Date}
			bySender[key] = g
			groups = append(groups, g)
		}
		g.Count++
		if !m.Flags.Seen {
			g.Unread++
		}
		g.Latest = max(g.Latest, m.Date)
		if g.Sender.Name == nil {
			g.Sender.Name = from.Name
		}
		g.Messages = append(g.Messages, m)
	}
	for _, g := range groups {
		slices.SortStableFunc(g.Messages, func(a, b model.MessageSummary) int { return cmp.Compare(b.Date, a.Date) })
		g.Messages = g.Messages[:min(len(g.Messages), maxPerSender)]
	}
	slices.SortStableFunc(groups, func(a, b *senderGroup) int { return cmp.Compare(b.Latest, a.Latest) })
	return groups
}

// screenerDecide allows or blocks a sender: remembers it and moves their
// messages from the Screener folder to the inbox, or to Junk.
func (c *Client) screenerDecide(ctx context.Context, email string, allow bool) (screenerDecision, error) {
	email, err := senderAddress(email)
	if err != nil {
		return screenerDecision{}, err
	}
	folder, err := c.existingScreenerFolder(ctx)
	if err != nil {
		return screenerDecision{}, err
	}
	var theirs []model.MessageSummary
	if folder != "" {
		theirs, err = c.withConn(ctx, twice, func(ctx context.Context, conn *imap.Conn) ([]model.MessageSummary, error) {
			sel, err := conn.Select(ctx, folder)
			if err != nil || sel.Exists == 0 {
				return nil, err
			}
			uids, err := conn.Search(ctx, "FROM "+imap.Quote(email))
			if err != nil {
				return nil, err
			}
			return conn.FetchSummaries(ctx, folder, uids)
		})
		if err != nil {
			return screenerDecision{}, err
		}
	}

	entry := screenedSender{Email: email, At: nowMS()}
	var uids []uint32
	for _, m := range theirs {
		// FROM searches for a part of the field: keep the sender's own.
		if len(m.From) == 0 || netx.LowerASCII(m.From[0].Email) != email {
			continue
		}
		uids = append(uids, m.UID)
		if entry.Name == nil {
			entry.Name = m.From[0].Name
		}
	}
	err = c.updateScreener(func(s *screenerState) {
		// Without a mark, blocking someone starts with the next message.
		s.forget(email)
		if allow {
			s.Allowed = append(s.Allowed, entry)
		} else {
			s.Blocked = append(s.Blocked, entry)
		}
	})
	if err != nil {
		return screenerDecision{}, err
	}
	decision := screenerDecision{Email: email}
	if len(uids) == 0 {
		return decision, nil
	}
	var went moved
	if allow {
		went, err = c.moveMessages(ctx, folder, uids, inbox)
	} else {
		went, err = c.junk(ctx, folder, uids, true)
	}
	if err != nil {
		return screenerDecision{}, err
	}
	decision.Moved = &went
	return decision, nil
}

// screenerUndo takes an allow or block back: the sender is forgotten and the
// messages that it moved go back to the Screener folder.
func (c *Client) screenerUndo(ctx context.Context, email string, went *moved) error {
	email, err := senderAddress(email)
	if err != nil {
		return err
	}
	if err := c.updateScreener(func(s *screenerState) { s.forget(email) }); err != nil {
		return err
	}
	if went == nil || len(went.UIDs) == 0 {
		return nil
	}
	folder, err := c.screenerFolder(ctx)
	if err != nil || went.Folder == folder {
		return err
	}
	junk, ok, err := c.rolePath(ctx, model.RoleJunk)
	if err != nil {
		return err
	}
	if ok && junk == went.Folder {
		// Servers without keywords refuse; the move is what matters.
		_ = c.inFolder(ctx, twice, junk, func(ctx context.Context, conn *imap.Conn) error {
			return conn.StoreFlags(ctx, went.UIDs, nil, []string{"$Junk"})
		})
	}
	_, err = c.moveMessages(ctx, went.Folder, went.UIDs, folder)
	return err
}

// dispatchScreener answers the screener.* methods.
func (c *Client) dispatchScreener(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	type sender struct {
		Email string `json:"email"`
	}
	switch method {
	case "screener.get":
		return c.screenerSettings(), nil
	case "screener.setEnabled":
		return answer(raw, func(p struct {
			Enabled bool `json:"enabled"`
		}) (screenerSettings, error) {
			return c.setScreener(ctx, p.Enabled)
		})
	case "screener.list":
		return result(c.screenerList(ctx))
	case "screener.decide":
		return answer(raw, func(p struct {
			sender
			Verdict string `json:"verdict"`
		}) (screenerDecision, error) {
			if p.Verdict != "allow" && p.Verdict != "block" {
				return screenerDecision{}, badParams(fmt.Errorf("unknown verdict %q", p.Verdict))
			}
			return c.screenerDecide(ctx, p.Email, p.Verdict == "allow")
		})
	case "screener.undo":
		return perform(raw, func(p struct {
			sender
			Moved *moved `json:"moved"`
		}) error {
			return c.screenerUndo(ctx, p.Email, p.Moved)
		})
	case "screener.forget":
		return answer(raw, func(p sender) (screenerSettings, error) { return c.screenerForget(p.Email) })
	}
	return nil, unknownMethod(method)
}
