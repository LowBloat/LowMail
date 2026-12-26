package imapd

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// quotaLimit is the limit of STORAGE, in KiB. Nothing enforces it.
const quotaLimit = 102_400

// defaultKeywords are in the FLAGS of every mailbox.
var defaultKeywords = []string{"$Forwarded", "$Junk", "$NotJunk", "$MDNSent"}

// selectMailbox is SELECT, or EXAMINE with readOnly.
func (s *session) selectMailbox(p *wire.Parser, readOnly bool) (string, error) {
	name, err := mailboxArg(p)
	if err != nil {
		return "", err
	}
	known, err := s.selectParams(p)
	if err != nil {
		return "", err
	}
	s.selected = nil
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, name)
	if mbox == nil {
		return "", missingMailbox
	}

	sel := &selection{mailbox: name, uidValidity: mbox.UIDValidity, readOnly: readOnly, recent: map[uint32]bool{}}
	flags := slices.Concat(mailstore.SystemFlags[:], defaultKeywords)
	unseen := 0
	for i := range mbox.Messages {
		m := &mbox.Messages[i]
		if m.Recent {
			sel.recent[m.UID] = true
			m.Recent = readOnly
		}
		for _, f := range m.Flags {
			if !strings.HasPrefix(f, `\`) {
				flags, _ = mailstore.AddFlag(flags, f)
			}
		}
		if unseen == 0 && !m.HasFlag(`\Seen`) {
			unseen = i + 1
		}
		sel.known = append(sel.known, knownMessage{m.UID, m.Flags})
	}
	sel.maxUID = sel.lastUID()

	list := strings.Join(flags, " ")
	s.untagged("FLAGS (%s)", list)
	switch {
	case readOnly:
		s.untagged("OK [PERMANENTFLAGS ()] Read-only mailbox")
	case state.KeywordsLocked:
		s.untagged("OK [PERMANENTFLAGS (%s)] Flags permitted", list)
	default:
		s.untagged(`OK [PERMANENTFLAGS (%s \*)] Flags permitted`, list)
	}
	s.untagged("%d EXISTS", len(mbox.Messages))
	s.untagged("%d RECENT", len(sel.recent))
	if unseen > 0 {
		s.untagged("OK [UNSEEN %d] First unseen", unseen)
	}
	s.untagged("OK [UIDVALIDITY %d] UIDs valid", mbox.UIDValidity)
	s.untagged("OK [UIDNEXT %d] Predicted next UID", mbox.UIDNext)
	if s.condstore {
		s.untagged("OK [HIGHESTMODSEQ %d] Highest", mbox.HighestModSeq)
	}
	// What the client knows is worth nothing under another UIDVALIDITY.
	if known != nil && known.uidValidity == mbox.UIDValidity {
		s.resync(mbox, sel, known)
	}
	s.selected = sel
	if readOnly {
		return "[READ-ONLY] EXAMINE completed", nil
	}
	return "[READ-WRITE] SELECT completed", nil
}

// resyncParam is the parameter QRESYNC of SELECT: the state of the mailbox
// that the client has a copy of.
type resyncParam struct {
	uidValidity uint32
	modSeq      uint64
	// uids are the messages in that copy, nil when the client does not say.
	uids wire.SeqSet
}

// resync answers with what has changed since then (RFC 7162 section 3.2.5).
func (s *session) resync(mbox *mailstore.Mailbox, sel *selection, known *resyncParam) {
	wanted := func(uid uint32) bool { return known.uids == nil || known.uids.Contains(uid, mbox.UIDNext-1) }
	s.vanishedEarlier(mbox, known.modSeq, wanted)
	for i, m := range mbox.Messages {
		if m.ModSeq > known.modSeq && wanted(m.UID) {
			s.untagged("%d FETCH (UID %d FLAGS %s MODSEQ (%d))", i+1, m.UID, wire.FormatFlags(m.Flags, sel.recent[m.UID]), m.ModSeq)
		}
	}
}

// vanishedEarlier says which of the wanted UIDs were removed after a
// mod-sequence.
func (s *session) vanishedEarlier(mbox *mailstore.Mailbox, since uint64, wanted func(uid uint32) bool) {
	var gone []uint32
	for _, e := range mbox.Expunged {
		if e.ModSeq > since && wanted(e.UID) {
			gone = append(gone, e.UID)
		}
	}
	if len(gone) > 0 {
		slices.Sort(gone)
		s.untagged("VANISHED (EARLIER) %s", wire.FormatUIDSet(slices.Compact(gone)))
	}
}

// selectParams reads the parameters of SELECT and EXAMINE (RFC 7162):
// "(CONDSTORE)", which enables it, and "(QRESYNC (uidvalidity modseq
// [known-uids [seq-match-data]]))", which has to be enabled already. The
// result is nil without a QRESYNC.
func (s *session) selectParams(p *wire.Parser) (*resyncParam, error) {
	if !p.SkipSpace() || p.AtEnd() {
		return nil, p.End()
	}
	if err := p.Expect('('); err != nil {
		return nil, err
	}
	var known *resyncParam
	for {
		p.SkipSpace()
		if p.Eat(')') {
			return known, p.End()
		}
		name, err := p.Atom()
		if err != nil {
			return nil, err
		}
		switch name = wire.Upper(name); {
		case name == "CONDSTORE" && s.offersCondstore:
			s.condstore = true
		case name == "QRESYNC" && s.qresync:
			if known, err = parseResync(p); err != nil {
				return nil, err
			}
		case name == "QRESYNC":
			return nil, bad("QRESYNC is not enabled")
		default:
			return nil, bad("Unknown select parameter %s", name)
		}
		if p.AtEnd() {
			return nil, bad("Unterminated select parameters")
		}
	}
}

func parseResync(p *wire.Parser) (*resyncParam, error) {
	if err := p.Space(); err != nil {
		return nil, err
	}
	if err := p.Expect('('); err != nil {
		return nil, err
	}
	var known resyncParam
	var err error
	if known.uidValidity, err = p.Number(); err != nil {
		return nil, err
	}
	if err := p.Space(); err != nil {
		return nil, err
	}
	if known.modSeq, err = p.Number64(); err != nil {
		return nil, err
	}
	if p.SkipSpace() && p.Peek() != '(' {
		if known.uids, err = p.SequenceSet(); err != nil {
			return nil, err
		}
		p.SkipSpace()
	}
	if p.Eat('(') {
		// The sequence match data makes the answer shorter. It gets all of it.
		if _, err := p.SequenceSet(); err != nil {
			return nil, err
		}
		if _, err := setArg(p); err != nil {
			return nil, err
		}
		if err := p.Expect(')'); err != nil {
			return nil, err
		}
	}
	if err := p.Expect(')'); err != nil {
		return nil, err
	}
	if known.uidValidity == 0 || known.modSeq == 0 {
		return nil, bad("Invalid QRESYNC parameter")
	}
	return &known, nil
}

func (s *session) create(p *wire.Parser) (string, error) {
	name, err := lastMailboxArg(p)
	if err != nil {
		return "", err
	}
	if name == "INBOX" {
		return "", refusal("[ALREADYEXISTS] INBOX already exists")
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	switch state.CreateMailbox(s.user, name, "") {
	case nil:
		s.store.Notify()
		return "CREATE completed", nil
	case mailstore.ErrExists:
		return "", refusal("[ALREADYEXISTS] Mailbox already exists")
	}
	return "", invalidMailbox
}

func (s *session) delete(p *wire.Parser) (string, error) {
	name, err := lastMailboxArg(p)
	if err != nil {
		return "", err
	}
	if name == "INBOX" {
		return "", refusal("INBOX cannot be deleted")
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	account := state.Account(s.user)
	if account.Mailboxes[name] == nil {
		return "", missingMailbox
	}
	if account.HasChildren(name) {
		return "", refusal("[HASCHILDREN] Mailbox has children")
	}
	delete(account.Mailboxes, name)
	s.store.Notify()
	return "DELETE completed", nil
}

func (s *session) rename(p *wire.Parser) (string, error) {
	from, err := mailboxArg(p)
	if err != nil {
		return "", err
	}
	to, err := lastMailboxArg(p)
	if err != nil {
		return "", err
	}
	if to == "INBOX" {
		return "", refusal("[ALREADYEXISTS] INBOX already exists")
	}
	below := from + mailstore.Delimiter
	if strings.HasPrefix(to, below) {
		return "", refusal("Cannot rename a mailbox into itself")
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	mailboxes := state.Account(s.user).Mailboxes
	if mailboxes[from] == nil {
		return "", missingMailbox
	}
	if mailboxes[to] != nil {
		return "", refusal("[ALREADYEXISTS] Target mailbox already exists")
	}
	if from == "INBOX" {
		// The messages move and an empty INBOX stays, with the mailboxes
		// below it (RFC 3501 section 6.3.5).
		if state.CreateMailbox(s.user, to, "") != nil {
			return "", invalidMailbox
		}
		inbox := mailboxes["INBOX"]
		for _, m := range inbox.Messages {
			mailboxes[to].Append(m.Data, m.Flags, m.InternalDate)
		}
		inbox.RemoveWhere(func(mailstore.Message) bool { return true })
	} else {
		if i := strings.LastIndex(to, mailstore.Delimiter); i >= 0 && mailboxes[to[:i]] == nil && state.CreateMailbox(s.user, to[:i], "") != nil {
			return "", invalidMailbox
		}
		for _, old := range slices.Collect(maps.Keys(mailboxes)) {
			if old != from && !strings.HasPrefix(old, below) {
				continue
			}
			mbox := mailboxes[old]
			delete(mailboxes, old)
			mbox.Name = to + old[len(from):]
			mailboxes[mbox.Name] = mbox
		}
	}
	s.store.Notify()
	return "RENAME completed", nil
}

func (s *session) subscribe(p *wire.Parser, on bool) (string, error) {
	name, err := lastMailboxArg(p)
	if err != nil {
		return "", err
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, name)
	if mbox != nil {
		mbox.Subscribed = on
	}
	if !on {
		return "UNSUBSCRIBE completed", nil
	}
	if mbox == nil {
		return "", missingMailbox
	}
	return "SUBSCRIBE completed", nil
}

// listParams are the arguments of LIST or LSUB.
type listParams struct {
	// patterns include the reference name.
	patterns []string
	// specialOnly and subscribedOnly leave out all other mailboxes.
	specialOnly, subscribedOnly bool
	// showSubscribed marks the subscribed mailboxes.
	showSubscribed bool
}

// list is LIST, with the options for special-use and subscribed mailboxes
// (RFC 5258, RFC 6154), or LSUB.
func (s *session) list(p *wire.Parser, lsub bool) (string, error) {
	word := "LIST"
	if lsub {
		word = "LSUB"
	}
	params, err := parseList(p, lsub)
	if err != nil {
		return "", err
	}
	if params.patterns == nil {
		s.untagged(`%s (\Noselect) "/" ""`, word)
		return word + " completed", nil
	}

	state := s.store.Lock()
	defer s.store.Unlock()
	account := state.Account(s.user)
	inboxFirst := func(a, b *mailstore.Mailbox) int {
		if (a.Name == "INBOX") != (b.Name == "INBOX") {
			if a.Name == "INBOX" {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	}
	for _, mbox := range slices.SortedFunc(maps.Values(account.Mailboxes), inboxFirst) {
		listed := slices.ContainsFunc(params.patterns, func(pattern string) bool { return matchMailbox(pattern, mbox.Name) })
		if !listed || params.subscribedOnly && !mbox.Subscribed || params.specialOnly && mbox.SpecialUse == "" {
			continue
		}
		var attributes []string
		if mbox.SpecialUse != "" {
			attributes = append(attributes, string(mbox.SpecialUse))
		}
		if account.HasChildren(mbox.Name) {
			attributes = append(attributes, `\HasChildren`)
		} else {
			attributes = append(attributes, `\HasNoChildren`)
		}
		if params.showSubscribed && mbox.Subscribed {
			attributes = append(attributes, `\Subscribed`)
		}
		s.untagged(`%s (%s) "/" %s`, word, strings.Join(attributes, " "), wire.FormatString(mbox.Name))
	}
	return word + " completed", nil
}

// parseList reads `[(options)] reference pattern-or-(patterns) [RETURN
// (options)]`. Options without a meaning here are ignored. There are no
// patterns in the result when the client only asks for the delimiter.
func parseList(p *wire.Parser, lsub bool) (listParams, error) {
	params := listParams{subscribedOnly: lsub}
	if err := p.Space(); err != nil {
		return params, err
	}
	if !lsub && p.Peek() == '(' {
		options, err := p.AtomList()
		if err != nil {
			return params, err
		}
		params.specialOnly = slices.Contains(options, "SPECIAL-USE")
		params.subscribedOnly = slices.Contains(options, "SUBSCRIBED")
		params.showSubscribed = params.subscribedOnly
		if err := p.Space(); err != nil {
			return params, err
		}
	}
	reference, err := p.ListMailbox()
	if err != nil {
		return params, err
	}
	if err := p.Space(); err != nil {
		return params, err
	}
	patterns, err := parsePatterns(p)
	if err != nil {
		return params, err
	}
	if p.SkipSpace() && p.Keyword("RETURN") {
		if err := p.Space(); err != nil {
			return params, err
		}
		options, err := p.AtomList()
		if err != nil {
			return params, err
		}
		if slices.Contains(options, "SUBSCRIBED") {
			params.showSubscribed = true
		}
	}
	if len(patterns) != 1 || patterns[0] != "" {
		params.patterns = make([]string, len(patterns))
		for i, pattern := range patterns {
			params.patterns[i] = normalizePattern(reference + pattern)
		}
	}
	return params, p.End()
}

func parsePatterns(p *wire.Parser) ([]string, error) {
	if !p.Eat('(') {
		pattern, err := p.ListMailbox()
		return []string{pattern}, err
	}
	var patterns []string
	for {
		p.SkipSpace()
		if p.Eat(')') {
			return patterns, nil
		}
		pattern, err := p.ListMailbox()
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, pattern)
		if p.AtEnd() {
			return nil, bad("Unterminated pattern list")
		}
	}
}

// normalizePattern writes the INBOX at the start of a pattern the way the
// store does, whatever its letter case.
func normalizePattern(pattern string) string {
	head, _, _ := strings.Cut(pattern, mailstore.Delimiter)
	if wire.EqualFold(head, "INBOX") {
		return "INBOX" + pattern[len(head):]
	}
	return pattern
}

// matchMailbox says whether a name matches a pattern, where "*" stands for
// anything and "%" for anything within one level. The work is the length of
// the one times that of the other, whatever the wildcards: "*%*%*%..." must
// not stop the server.
func matchMailbox(pattern, name string) bool {
	// reach[i] says that the pattern so far can match the first i bytes.
	reach := make([]bool, len(name)+1)
	reach[0] = true
	for _, c := range []byte(pattern) {
		next := make([]bool, len(name)+1)
		if c == '*' || c == '%' {
			open := false
			for i := range next {
				open = open || reach[i]
				next[i] = open
				if c == '%' && i < len(name) && name[i] == mailstore.Delimiter[0] {
					open = false
				}
			}
		} else {
			for i := range len(name) {
				next[i+1] = reach[i] && name[i] == c
			}
		}
		reach = next
	}
	return reach[len(name)]
}

func (s *session) status(p *wire.Parser) (string, error) {
	name, err := mailboxArg(p)
	if err != nil {
		return "", err
	}
	if err := p.Space(); err != nil {
		return "", err
	}
	items, err := p.AtomList()
	if err != nil {
		return "", err
	}
	if err := p.End(); err != nil {
		return "", err
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, name)
	if mbox == nil {
		return "", missingMailbox
	}
	for i, item := range items {
		var value uint64
		switch {
		case item == "MESSAGES":
			value = uint64(len(mbox.Messages))
		case item == "RECENT":
			value = uint64(mbox.Recent())
		case item == "UIDNEXT":
			value = uint64(mbox.UIDNext)
		case item == "UIDVALIDITY":
			value = uint64(mbox.UIDValidity)
		case item == "UNSEEN":
			value = uint64(mbox.Unseen())
		case item == "HIGHESTMODSEQ" && s.offersCondstore:
			value = mbox.HighestModSeq
		default:
			return "", bad("Unknown status item %s", item)
		}
		items[i] = item + " " + strconv.FormatUint(value, 10)
	}
	s.untagged("STATUS %s (%s)", wire.FormatString(name), strings.Join(items, " "))
	return "STATUS completed", nil
}

func (s *session) append(p *wire.Parser) (string, error) {
	name, err := mailboxArg(p)
	if err != nil {
		return "", err
	}
	if err := p.Space(); err != nil {
		return "", err
	}
	var flags []string
	if p.Peek() == '(' {
		list, err := p.FlagList()
		if err != nil {
			return "", err
		}
		if flags, err = clientFlags(list); err != nil {
			return "", err
		}
		if err := p.Space(); err != nil {
			return "", err
		}
	}
	date := time.Now()
	if p.Peek() == '"' {
		if date, err = p.DateTime(); err != nil {
			return "", err
		}
		if err := p.Space(); err != nil {
			return "", err
		}
	}
	if p.Peek() != '{' {
		return "", bad("Expected message literal")
	}
	raw, err := p.Literal()
	if err != nil {
		return "", err
	}
	if err := p.End(); err != nil {
		return "", err
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, name)
	if mbox == nil {
		return "", refusal("[TRYCREATE] Mailbox does not exist")
	}
	uid := mbox.Append(mailstore.NewMessageData(raw), flags, date)
	s.store.Notify()
	return fmt.Sprintf("[APPENDUID %d %d] APPEND completed", mbox.UIDValidity, uid), nil
}

// quotaRoot is GETQUOTAROOT (RFC 9208): all mailboxes of a user share the root
// "".
func (s *session) quotaRoot(p *wire.Parser) (string, error) {
	name, err := lastMailboxArg(p)
	if err != nil {
		return "", err
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	if state.Mailbox(s.user, name) == nil {
		return "", missingMailbox
	}
	s.untagged(`QUOTAROOT %s ""`, wire.FormatString(name))
	s.storageQuota(state)
	return "GETQUOTAROOT completed", nil
}

func (s *session) quota(p *wire.Parser) (string, error) {
	root, err := textArg(p)
	if err != nil {
		return "", err
	}
	if err := p.End(); err != nil {
		return "", err
	}
	if root != "" {
		return "", refusal("No such quota root")
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	s.storageQuota(state)
	return "GETQUOTA completed", nil
}

func (s *session) storageQuota(state *mailstore.State) {
	s.untagged(`QUOTA "" (STORAGE %d %d)`, (state.Usage(s.user)+1023)/1024, quotaLimit)
}
