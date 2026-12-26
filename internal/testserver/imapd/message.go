package imapd

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// clientFlags checks the flags that a client wants to store. \Recent is not
// for clients and is left out.
func clientFlags(flags []string) ([]string, error) {
	var out []string
	for _, flag := range flags {
		flag = mailstore.CanonicalFlag(flag)
		if flag == `\Recent` {
			continue
		}
		if strings.HasPrefix(flag, `\`) && !slices.Contains(mailstore.SystemFlags[:], flag) {
			return nil, bad("Invalid flag %s", flag)
		}
		out, _ = mailstore.AddFlag(out, flag)
	}
	return out, nil
}

// expungeWhere removes messages of the selected mailbox. The next sync tells
// this client about it, like all others.
func (s *session) expungeWhere(remove func(mailstore.Message) bool) {
	state := s.store.Lock()
	defer s.store.Unlock()
	if mbox := state.Mailbox(s.user, s.selected.mailbox); mbox != nil && mbox.RemoveWhere(remove) {
		s.store.Notify()
	}
}

func isDeleted(m mailstore.Message) bool { return m.HasFlag(`\Deleted`) }

// close is CLOSE: it expunges without telling the client.
func (s *session) close() (string, error) {
	if !s.selected.readOnly {
		s.expungeWhere(isDeleted)
	}
	s.selected = nil
	return "CLOSE completed", nil
}

func (s *session) expunge(p *wire.Parser, uid bool) (string, error) {
	remove := isDeleted
	if uid {
		set, err := setArg(p)
		if err != nil {
			return "", err
		}
		last := s.selected.lastUID()
		remove = func(m mailstore.Message) bool { return isDeleted(m) && set.Contains(m.UID, last) }
	}
	if err := p.End(); err != nil {
		return "", err
	}
	if s.selected.readOnly {
		return "", readOnlyMailbox
	}
	s.expungeWhere(remove)
	return "EXPUNGE completed", nil
}

// find searches the selected mailbox. The matches are in the order of their
// sequence numbers.
func (s *session) find(wanted filter) []candidate {
	sel := s.selected
	last := highest{seq: uint32(len(sel.known)), uid: sel.lastUID()}
	return slices.DeleteFunc(s.candidates(), func(c candidate) bool { return !wanted(&c, last) })
}

// candidates are all messages that the client knows and that are still there.
func (s *session) candidates() []candidate {
	sel := s.selected
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, sel.mailbox)
	if mbox == nil {
		return nil
	}
	var list []candidate
	for i, k := range sel.known {
		if m, ok := mbox.Find(k.uid); ok {
			m.Recent = sel.recent[k.uid]
			list = append(list, candidate{seq: uint32(i + 1), Message: m})
		}
	}
	return list
}

// numbers adds the answer of SEARCH or SORT.
func (s *session) numbers(word string, hits []candidate, uid bool) {
	line := []byte(word)
	for _, c := range hits {
		line = append(line, ' ')
		line = strconv.AppendUint(line, uint64(c.number(uid)), 10)
	}
	s.untagged("%s", line)
}

func (s *session) search(p *wire.Parser, uid bool) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	if p.Keyword("CHARSET") {
		if err := charsetArg(p); err != nil {
			return "", err
		}
		if err := p.Space(); err != nil {
			return "", err
		}
	}
	wanted, err := parseSearch(p)
	if err != nil {
		return "", err
	}
	s.numbers("SEARCH", s.find(wanted), uid)
	return "SEARCH completed", nil
}

// searchArgs reads the charset and the search keys at the end of SORT and
// THREAD.
func searchArgs(p *wire.Parser) (filter, error) {
	if err := charsetArg(p); err != nil {
		return nil, err
	}
	if err := p.Space(); err != nil {
		return nil, err
	}
	return parseSearch(p)
}

func (s *session) sort(p *wire.Parser, uid bool) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	criteria, err := parseSortCriteria(p)
	if err != nil {
		return "", err
	}
	wanted, err := searchArgs(p)
	if err != nil {
		return "", err
	}
	hits := s.find(wanted)
	sortCandidates(hits, criteria)
	s.numbers("SORT", hits, uid)
	return "SORT completed", nil
}

func (s *session) thread(p *wire.Parser, uid bool) (string, error) {
	if err := p.Space(); err != nil {
		return "", err
	}
	algorithm, err := p.Atom()
	if err != nil {
		return "", err
	}
	if !wire.EqualFold(algorithm, "REFERENCES") {
		return "", bad("unsupported thread algorithm %s", algorithm)
	}
	wanted, err := searchArgs(p)
	if err != nil {
		return "", err
	}
	if threads := threadByReferences(s.find(wanted), uid); threads != "" {
		s.untagged("THREAD %s", threads)
	} else {
		s.untagged("THREAD")
	}
	return "THREAD completed", nil
}

// fetchModifiers are the ones of RFC 7162.
type fetchModifiers struct {
	// changedSince leaves out the messages without a change after since.
	changedSince bool
	since        uint64
	// vanished also asks for the messages removed after since.
	vanished bool
}

func (s *session) fetchModifiers(p *wire.Parser, uid bool) (fetchModifiers, error) {
	var mod fetchModifiers
	if !p.SkipSpace() || p.AtEnd() {
		return mod, p.End()
	}
	if err := p.Expect('('); err != nil {
		return mod, err
	}
	for {
		p.SkipSpace()
		if p.Eat(')') {
			break
		}
		name, err := p.Atom()
		if err != nil {
			return mod, err
		}
		switch name = wire.Upper(name); {
		case name == "CHANGEDSINCE" && s.offersCondstore:
			if err := p.Space(); err != nil {
				return mod, err
			}
			if mod.since, err = p.Number64(); err != nil {
				return mod, err
			}
			mod.changedSince = true
		case name == "VANISHED" && uid && s.qresync:
			mod.vanished = true
		default:
			return mod, bad("Unknown FETCH modifier %s", name)
		}
		if p.AtEnd() {
			return mod, bad("Unterminated FETCH modifiers")
		}
	}
	if err := p.End(); err != nil {
		return mod, err
	}
	if mod.vanished && !mod.changedSince {
		return mod, bad("VANISHED needs CHANGEDSINCE")
	}
	return mod, nil
}

func (s *session) fetch(p *wire.Parser, uid bool) (string, error) {
	set, err := setArg(p)
	if err != nil {
		return "", err
	}
	if err := p.Space(); err != nil {
		return "", err
	}
	items, err := parseFetchItems(p)
	if err != nil {
		return "", err
	}
	mod, err := s.fetchModifiers(p, uid)
	if err != nil {
		return "", err
	}
	modSeq := hasItem(items, itemModSeq)
	if modSeq && !s.offersCondstore {
		return "", bad("unsupported fetch attribute MODSEQ")
	}
	if modSeq || mod.changedSince {
		// Asking for mod-sequences enables CONDSTORE (RFC 7162 section 3.1).
		s.condstore = true
		if !modSeq {
			items = append(items, fetchItem{name: itemModSeq})
		}
	}
	if uid && !hasItem(items, itemUID) {
		items = slices.Insert(items, 0, fetchItem{name: itemUID})
	}
	if mod.vanished {
		s.fetchVanished(set, mod.since)
	}

	sel := s.selected
	markSeen := !sel.readOnly && slices.ContainsFunc(items, fetchItem.setsSeen)
	notify := false
	for _, i := range sel.targets(set, uid) {
		m, changed, ok := s.fetchMessage(sel.known[i].uid, markSeen)
		if !ok {
			continue
		}
		list := items
		if changed {
			notify = true
			sel.known[i].flags = m.Flags
			// The client is told about \Seen even if it did not ask.
			list = slices.Clip(list)
			if !hasItem(items, itemFlags) {
				list = append(list, fetchItem{name: itemFlags})
			}
			if s.condstore && !hasItem(items, itemModSeq) {
				list = append(list, fetchItem{name: itemModSeq})
			}
		}
		if mod.changedSince && m.ModSeq <= mod.since {
			continue
		}
		m.Recent = sel.recent[m.UID]
		s.out = appendFetch(s.out, i+1, list, m)
	}
	if notify {
		s.store.Notify()
	}
	return "FETCH completed", nil
}

func (s *session) fetchVanished(set wire.SeqSet, since uint64) {
	last := s.selected.lastUID()
	state := s.store.Lock()
	defer s.store.Unlock()
	if mbox := state.Mailbox(s.user, s.selected.mailbox); mbox != nil {
		s.vanishedEarlier(mbox, since, func(uid uint32) bool { return set.Contains(uid, last) })
	}
}

// fetchMessage is a message of the selected mailbox; changed says that it did
// not have \Seen before. It is not ok when another connection has removed the
// message.
func (s *session) fetchMessage(uid uint32, markSeen bool) (m mailstore.Message, changed, ok bool) {
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, s.selected.mailbox)
	if mbox == nil {
		return m, false, false
	}
	i, ok := mbox.Position(uid)
	if !ok {
		return m, false, false
	}
	if markSeen {
		mbox.Messages[i].Flags, changed = mailstore.AddFlag(mbox.Messages[i].Flags, `\Seen`)
		if changed {
			mbox.Touch(i)
		}
	}
	return mbox.Messages[i], changed, true
}

// changeFlags is what STORE does with the flags of each message.
type changeFlags func(old, flags []string) []string

func replaceFlags(_, flags []string) []string { return flags }

func addFlags(old, flags []string) []string {
	for _, f := range flags {
		old, _ = mailstore.AddFlag(old, f)
	}
	return old
}

func removeFlags(old, flags []string) []string {
	for _, f := range flags {
		old, _ = mailstore.RemoveFlag(old, f)
	}
	return old
}

func (s *session) storeFlags(p *wire.Parser, uid bool) (string, error) {
	set, err := setArg(p)
	if err != nil {
		return "", err
	}
	item, err := wordArg(p)
	if err != nil {
		return "", err
	}
	name, silent := strings.CutSuffix(item, ".SILENT")
	var change changeFlags
	switch name {
	case "FLAGS":
		change = replaceFlags
	case "+FLAGS":
		change = addFlags
	case "-FLAGS":
		change = removeFlags
	default:
		return "", bad("Unknown STORE item %s", item)
	}
	flags, err := storeFlagsArg(p)
	if err != nil {
		return "", err
	}
	sel := s.selected
	if sel.readOnly {
		return "", readOnlyMailbox
	}
	if name != "-FLAGS" {
		if err := s.checkKeywords(flags); err != nil {
			return "", err
		}
	}
	notify := false
	for _, i := range sel.targets(set, uid) {
		k := &sel.known[i]
		m, changed, ok := s.storeMessage(k.uid, func(old []string) []string { return change(old, flags) })
		if !ok {
			continue
		}
		notify = notify || changed
		k.flags = m.Flags
		if silent {
			continue
		}
		prefix := ""
		if uid {
			prefix = fmt.Sprintf("UID %d ", k.uid)
		}
		s.untagged("%d FETCH (%sFLAGS %s%s)", i+1, prefix, wire.FormatFlags(m.Flags, sel.recent[k.uid]), s.modSeqItem(m.ModSeq))
	}
	if notify {
		s.store.Notify()
	}
	return "STORE completed", nil
}

// storeFlagsArg reads the flags of STORE, which may come without parentheses.
func storeFlagsArg(p *wire.Parser) ([]string, error) {
	if err := p.Space(); err != nil {
		return nil, err
	}
	var list []string
	if p.Peek() == '(' {
		var err error
		if list, err = p.FlagList(); err != nil {
			return nil, err
		}
	} else {
		for {
			flag, err := p.Flag()
			if err != nil {
				return nil, err
			}
			list = append(list, flag)
			if !p.SkipSpace() || p.AtEnd() {
				break
			}
		}
	}
	if err := p.End(); err != nil {
		return nil, err
	}
	return clientFlags(list)
}

// checkKeywords refuses the keywords that the selected mailbox does not have
// when it takes no new ones.
func (s *session) checkKeywords(flags []string) error {
	state := s.store.Lock()
	defer s.store.Unlock()
	if !state.KeywordsLocked {
		return nil
	}
	mbox := state.Mailbox(s.user, s.selected.mailbox)
	for _, flag := range flags {
		if strings.HasPrefix(flag, `\`) || slices.Contains(defaultKeywords, flag) {
			continue
		}
		if mbox == nil || !slices.ContainsFunc(mbox.Messages, func(m mailstore.Message) bool { return m.HasFlag(flag) }) {
			return refusal("[CANNOT] Keyword " + flag + " cannot be stored")
		}
	}
	return nil
}

// storeMessage changes the flags of a message of the selected mailbox and
// returns the message; changed says whether they are others now.
func (s *session) storeMessage(uid uint32, change func(old []string) []string) (m mailstore.Message, changed, ok bool) {
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, s.selected.mailbox)
	if mbox == nil {
		return m, false, false
	}
	i, ok := mbox.Position(uid)
	if !ok {
		return m, false, false
	}
	old := mbox.Messages[i].Flags
	mbox.Messages[i].Flags = change(old)
	if changed = !sameFlags(old, mbox.Messages[i].Flags); changed {
		mbox.Touch(i)
	}
	return mbox.Messages[i], changed, true
}

func (s *session) copy(p *wire.Parser, uid bool) (string, error) {
	code, err := s.transfer(p, uid, false)
	if err != nil {
		return "", err
	}
	if code == "" {
		return "No messages copied", nil
	}
	return code + " COPY completed", nil
}

// move is MOVE (RFC 6851): the client learns the new UIDs first, and then
// that the messages are gone here.
func (s *session) move(p *wire.Parser, uid bool) (string, error) {
	code, err := s.transfer(p, uid, true)
	if err != nil {
		return "", err
	}
	if code == "" {
		return "No messages moved", nil
	}
	s.untagged("OK %s Moved", code)
	return "MOVE completed", nil
}

// transfer copies messages to another mailbox and, for a move, removes them
// from the selected one. It returns the response code COPYUID (RFC 4315), ""
// when there was nothing to copy.
func (s *session) transfer(p *wire.Parser, uid, remove bool) (code string, err error) {
	set, err := setArg(p)
	if err != nil {
		return "", err
	}
	name, err := lastMailboxArg(p)
	if err != nil {
		return "", err
	}
	sel := s.selected
	if remove && sel.readOnly {
		return "", readOnlyMailbox
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	target := state.Mailbox(s.user, name)
	if target == nil {
		return "", refusal("[TRYCREATE] Mailbox does not exist")
	}
	source := state.Mailbox(s.user, sel.mailbox)
	if source == nil {
		return "", nil
	}
	var from, to []uint32
	for _, i := range sel.targets(set, uid) {
		if m, ok := source.Find(sel.known[i].uid); ok {
			from = append(from, m.UID)
			to = append(to, target.Append(m.Data, m.Flags, m.InternalDate))
		}
	}
	if len(from) == 0 {
		return "", nil
	}
	if remove {
		source.RemoveWhere(func(m mailstore.Message) bool {
			_, moved := slices.BinarySearch(from, m.UID)
			return moved
		})
	}
	s.store.Notify()
	return fmt.Sprintf("[COPYUID %d %s %s]", target.UIDValidity, wire.FormatUIDSet(from), wire.FormatUIDSet(to)), nil
}
