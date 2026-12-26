package imap

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

// Selected is the folder a connection works in.
type Selected struct {
	Path string
	// UIDValidity is 0 when the server gives none.
	UIDValidity uint32
	// Exists is the number of messages.
	Exists uint32
	// UIDNext is 0 when the server gives none.
	UIDNext  uint32
	ReadOnly bool
	// NewKeywords: new keywords (labels) can be stored. The server says so
	// with \* in PERMANENTFLAGS, or with no PERMANENTFLAGS at all, when
	// every flag is permanent.
	NewKeywords bool
	// HighestModSeq when the folder was selected with CONDSTORE enabled
	// (RFC 7162), else 0. Not updated while the folder stays selected.
	HighestModSeq uint64
}

// Changed is a message whose flags changed since a mod-sequence (RFC 7162).
type Changed struct {
	UID   uint32
	Flags model.Flags
	// ModSeq is 0 when the server did not send it.
	ModSeq uint64
}

// Changes are what happened in a folder since a known state.
type Changes struct {
	Changed []Changed
	// Vanished are the UIDs removed, possibly with some that never were.
	Vanished []uint32
	// VanishedKnown is false when the server cannot tell what was removed
	// (CONDSTORE without QRESYNC); compare with AllUIDs then.
	VanishedKnown bool
}

// track keeps the number of messages current with what the server reports,
// and tells whether some came or went.
func (s *Selected) track(r response) (news bool) {
	switch d := r.(type) {
	case existsData:
		news = uint32(d) != s.Exists
		s.Exists = uint32(d)
	case expungeData:
		s.removed(1)
		news = true
	case vanishedData:
		if !d.earlier {
			for _, uids := range d.uids {
				s.removed(uids.size())
			}
			news = true
		}
	}
	return news
}

func (s *Selected) removed(n uint64) { s.Exists -= uint32(min(n, uint64(s.Exists))) }

// News changes whenever the server tells of messages that came to, or went
// from, the selected folder. It may do so in the answer to any command, and
// does not repeat it: Idle only reports what comes while it runs.
func (c *Conn) News() int { return c.news }

// IsSelected reports whether path is the folder selected.
func (c *Conn) IsSelected(path string) bool { return c.selected != nil && c.selected.Path == path }

// isEmpty reports that the selected folder has no messages: "1:*" is an
// error for some servers then.
func (c *Conn) isEmpty() bool { return c.selected != nil && c.selected.Exists == 0 }

// Select selects path unless it is already. A selected folder gets a NOOP
// instead; what it brings keeps the number of messages current.
func (c *Conn) Select(ctx context.Context, path string) (Selected, error) {
	if c.IsSelected(path) {
		if err := c.Noop(ctx); err != nil {
			return Selected{}, err
		}
		return *c.selected, nil
	}
	selected, _, err := c.selectWith(ctx, path, "")
	return selected, err
}

// SelectQResync selects path with QRESYNC (RFC 7162, section 3.2.5), handing
// the server the state the client knows: the answer has the messages removed
// since and the flags changed since, in the same round trip. When the
// UIDVALIDITY differs the server sends no changes and the caller starts
// over.
func (c *Conn) SelectQResync(ctx context.Context, path string, uidValidity uint32, modSeq uint64) (Selected, Changes, error) {
	return c.selectWith(ctx, path, fmt.Sprintf(" (QRESYNC (%d %d))", uidValidity, modSeq))
}

func (c *Conn) selectWith(ctx context.Context, path, parameter string) (Selected, Changes, error) {
	fresh := Selected{Path: path, NewKeywords: true}
	selected := fresh
	var changes changeSet
	command := "SELECT " + Quote(path) + parameter
	if err := checkCommand(command); err != nil {
		return Selected{}, Changes{}, err
	}
	c.selected = nil
	err := c.run(ctx, command, func(r response) {
		switch d := r.(type) {
		case existsData:
			selected.Exists = uint32(d)
		case *statusData:
			switch d.code.name {
			case "CLOSED":
				// What came before was about the folder selected
				// until now.
				selected, changes = fresh, changeSet{}
			case "UIDVALIDITY":
				selected.UIDValidity = d.code.number()
			case "UIDNEXT":
				selected.UIDNext = d.code.number()
			case "HIGHESTMODSEQ":
				if c.condStore {
					selected.HighestModSeq = d.code.number64()
				}
			case "READ-ONLY":
				selected.ReadOnly = true
			case "PERMANENTFLAGS":
				selected.NewKeywords = slices.Contains(d.code.words(), `\*`)
			}
		case vanishedData:
			changes.vanished = append(changes.vanished, d.uids...)
		case *fetchData:
			changes.add(d)
		}
	})
	if apperr.Is(err, apperr.Server) {
		err = apperr.NewNotFound("The folder does not exist.").WithDetail(apperr.From(err).Detail)
	}
	if err != nil {
		return Selected{}, Changes{}, err
	}
	c.selected = &selected
	return selected, changes.finish(true), nil
}

// ChangedSince lists the flags changed in the selected folder since a
// mod-sequence and, with QRESYNC, the messages removed since.
func (c *Conn) ChangedSince(ctx context.Context, modSeq uint64) (Changes, error) {
	var changes changeSet
	if c.isEmpty() && !c.qResync {
		return changes.finish(false), nil
	}
	set, vanished := "1:*", ""
	if c.qResync {
		// Not "1:*" here: the star is the highest UID left, so a server may
		// keep quiet about newer messages that were removed.
		set, vanished = fmt.Sprintf("1:%d", uint32(math.MaxUint32)), " VANISHED"
	}
	command := fmt.Sprintf("UID FETCH %s (UID FLAGS) (CHANGEDSINCE %d%s)", set, modSeq, vanished)
	err := c.run(ctx, command, func(r response) {
		switch d := r.(type) {
		case vanishedData:
			// Those removed just now come without EARLIER. They count too:
			// the changes after them can be in this answer, and then nobody
			// asks for the time of their removal again.
			changes.vanished = append(changes.vanished, d.uids...)
		case *fetchData:
			changes.add(d)
		}
	})
	if err != nil {
		return Changes{}, err
	}
	return changes.finish(c.qResync), nil
}

// changeSet collects the answer about a folder's changes.
type changeSet struct {
	changed  []Changed
	vanished []uidRange
}

func (s *changeSet) add(d *fetchData) {
	if d.uid != 0 && d.hasFlags {
		s.changed = append(s.changed, Changed{d.uid, flagsOf(d.flags), d.modSeq})
	}
}

// finish makes the result; tells is whether the server tells removals. One
// that names more than a folder can have counts as not telling.
func (s *changeSet) finish(tells bool) Changes {
	out := Changes{Changed: s.changed}
	if tells {
		out.Vanished, out.VanishedKnown = expand(s.vanished, maxUIDs)
	}
	return out
}

// AllFlags are the flags of every message of the selected folder, by UID.
func (c *Conn) AllFlags(ctx context.Context) (map[uint32]model.Flags, error) {
	out := map[uint32]model.Flags{}
	if c.isEmpty() {
		return out, nil
	}
	return out, c.readFlags(ctx, "1:*", out)
}

// FetchFlags are the flags of some messages in the selected folder; those
// missing from the answer no longer exist.
func (c *Conn) FetchFlags(ctx context.Context, uids []uint32) (map[uint32]model.Flags, error) {
	out := make(map[uint32]model.Flags, len(uids))
	for chunk := range slices.Chunk(uids, chunkSize) {
		if err := c.readFlags(ctx, uidSet(chunk), out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Conn) readFlags(ctx context.Context, set string, out map[uint32]model.Flags) error {
	return c.run(ctx, "UID FETCH "+set+" (UID FLAGS)", func(r response) {
		if d, ok := r.(*fetchData); ok && d.uid != 0 && d.hasFlags {
			out[d.uid] = flagsOf(d.flags)
		}
	})
}

// enableModSeq enables QRESYNC (or CONDSTORE alone) when the server offers
// it with ENABLE, so folders can be synchronized by mod-sequence. When the
// server refuses, the connection works as before.
func (c *Conn) enableModSeq(ctx context.Context) error {
	var want string
	switch {
	case !c.caps.Has("ENABLE"):
		return nil
	case c.caps.Has("QRESYNC"):
		want = "QRESYNC"
	case c.caps.Has("CONDSTORE"):
		want = "CONDSTORE"
	default:
		return nil
	}
	err := c.run(ctx, "ENABLE "+want, func(r response) {
		if enabled, ok := r.(enabledData); ok {
			c.qResync = c.qResync || slices.Contains(enabled, "QRESYNC")
			c.condStore = c.qResync || c.condStore || slices.Contains(enabled, "CONDSTORE")
		}
	})
	return ignoreRefusal(err)
}

// ignoreRefusal keeps only the errors that end the connection, for commands
// that may fail without harm.
func ignoreRefusal(err error) error {
	if apperr.Is(err, apperr.Server) {
		return nil
	}
	return err
}
