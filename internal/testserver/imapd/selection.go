package imapd

import (
	"fmt"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// selection is the selected mailbox as the client knows it. Other connections
// change the mailbox at any time, but known only changes together with the
// response that tells the client: sequence numbers are its indexes plus one.
type selection struct {
	mailbox     string
	uidValidity uint32
	readOnly    bool
	known       []knownMessage
	// maxUID is the highest UID the client was ever told, whether or not the
	// message is still there.
	maxUID uint32
	// recent has the UIDs of the messages that this session has seen first.
	recent map[uint32]bool
}

// knownMessage is what the client has been told about a message.
type knownMessage struct {
	uid   uint32
	flags []string
}

// lastUID is the UID that "*" stands for.
func (sel *selection) lastUID() uint32 {
	if len(sel.known) == 0 {
		return 0
	}
	return sel.known[len(sel.known)-1].uid
}

// targets are the indexes in known of the messages in a set of UIDs or of
// sequence numbers.
func (sel *selection) targets(set wire.SeqSet, uid bool) []int {
	var out []int
	for i, k := range sel.known {
		if uid && set.Contains(k.uid, sel.lastUID()) || !uid && set.Contains(uint32(i+1), uint32(len(sel.known))) {
			out = append(out, i)
		}
	}
	return out
}

// sameFlags compares two lists of flags without duplicates, in any order.
func sameFlags(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, flag := range a {
		if !mailstore.HasFlag(b, flag) {
			return false
		}
	}
	return true
}

// modSeqItem is the MODSEQ at the end of the FETCH responses that the client
// did not ask for by item, once it has enabled CONDSTORE.
func (s *session) modSeqItem(modSeq uint64) string {
	if !s.condstore {
		return ""
	}
	return fmt.Sprintf(" MODSEQ (%d)", modSeq)
}

// sync tells the client what other connections have changed.
func (s *session) sync(allowExpunge bool) {
	sel := s.selected
	if sel == nil {
		return
	}
	state := s.store.Lock()
	defer s.store.Unlock()
	mbox := state.Mailbox(s.user, sel.mailbox)
	if mbox == nil || mbox.UIDValidity != sel.uidValidity {
		if allowExpunge {
			s.forgetAll()
		}
		return
	}
	if allowExpunge {
		s.syncExpunged(mbox)
	}
	for i := range sel.known {
		k := &sel.known[i]
		if m, ok := mbox.Find(k.uid); ok && !sameFlags(m.Flags, k.flags) {
			k.flags = m.Flags
			s.untagged("%d FETCH (UID %d FLAGS %s%s)", i+1, k.uid, wire.FormatFlags(k.flags, sel.recent[k.uid]), s.modSeqItem(m.ModSeq))
		}
	}
	first, _ := mbox.Position(sel.maxUID + 1)
	arrived := mbox.Messages[first:]
	for i := range arrived {
		m := &arrived[i]
		if m.Recent && !sel.readOnly {
			m.Recent = false
			sel.recent[m.UID] = true
		}
		sel.known = append(sel.known, knownMessage{m.UID, m.Flags})
		sel.maxUID = m.UID
	}
	if len(arrived) > 0 {
		s.untagged("%d EXISTS", len(sel.known))
		s.untagged("%d RECENT", len(sel.recent))
	}
}

// syncExpunged tells the client which messages are gone.
func (s *session) syncExpunged(mbox *mailstore.Mailbox) {
	sel := s.selected
	var kept []knownMessage
	var gone []uint32
	for _, k := range sel.known {
		if _, ok := mbox.Position(k.uid); ok {
			kept = append(kept, k)
			continue
		}
		gone = append(gone, k.uid)
		delete(sel.recent, k.uid)
		if !s.qresync {
			// Each EXPUNGE counts without the messages before it.
			s.untagged("%d EXPUNGE", len(kept)+1)
		}
	}
	sel.known = kept
	if s.qresync && len(gone) > 0 {
		s.untagged("VANISHED %s", wire.FormatUIDSet(gone))
	}
}

// forgetAll is for a mailbox that was deleted, or that has other UIDs now:
// for this client every message is gone.
func (s *session) forgetAll() {
	sel := s.selected
	if s.qresync && len(sel.known) > 0 {
		gone := make([]uint32, len(sel.known))
		for i, k := range sel.known {
			gone[i] = k.uid
		}
		s.untagged("VANISHED %s", wire.FormatUIDSet(gone))
	}
	if !s.qresync {
		for i := len(sel.known); i > 0; i-- {
			s.untagged("%d EXPUNGE", i)
		}
	}
	sel.known = nil
	clear(sel.recent)
}

// idle is IDLE (RFC 2177): it tells the client about changes as they happen,
// until the client sends DONE.
func (s *session) idle(p *wire.Parser) (string, error) {
	if err := p.End(); err != nil {
		return "", err
	}
	changed := s.store.Changed()
	s.sync(true)
	s.out = append(s.out, "+ idling\r\n"...)
	if s.flush() != nil {
		return "", connectionLost
	}
	type result struct {
		line []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := s.reader.ReadLine(maxLine)
		done <- result{line, err}
	}()
	for {
		select {
		case r := <-done:
			if r.err != nil {
				return "", refusal("Connection closed")
			}
			if !wire.EqualFold(string(wire.TrimEOL(r.line)), "DONE") {
				return "", bad("Expected DONE")
			}
			return "IDLE terminated", nil
		case <-changed:
			changed = s.store.Changed()
			s.sync(true)
			if s.flush() != nil {
				// Nothing uses the reader any more once this has returned.
				_ = s.conn.Close()
				<-done
				return "", connectionLost
			}
		}
	}
}
