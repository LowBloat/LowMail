package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// parts stores values that are too long for one entry of the backend in
// several. Windows takes 1280 characters, and Microsoft's refresh tokens are
// often longer: those accounts could not be kept signed in otherwise.
//
// A value that fits is one entry with nothing added, as the versions up to
// 0.3.0 wrote it. A longer one is cut into the entries <id>#a-0, <id>#a-1...
// and the entry of the id names them. The entries of the next value go to slot
// b, and the entry of the id changes last: a crash in the middle leaves the
// value before whole.
type parts struct {
	backend
	// max is the most one entry holds, counted with size.
	max  int
	size func(r rune) int
}

// marker begins the entry that names the others. No secret begins with it; one
// that did would be stored in parts.
const marker = "\x01"

type index struct {
	slot  string
	count int
	sum   string
}

func (x index) String() string {
	return fmt.Sprintf("%sparts:%s:%d:%s", marker, x.slot, x.count, x.sum)
}

func parseIndex(s string) (index, bool) {
	fields := strings.Split(strings.TrimPrefix(s, marker), ":")
	if len(fields) != 4 || fields[0] != "parts" {
		return index{}, false
	}
	n, err := strconv.Atoi(fields[2])
	return index{slot: fields[1], count: n, sum: fields[3]}, err == nil && n > 0
}

func partID(id, slot string, i int) string { return fmt.Sprintf("%s#%s-%d", id, slot, i) }

func checksum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

func (p parts) get(id string) (string, error) {
	value, err := p.backend.get(id)
	if err != nil || !strings.HasPrefix(value, marker) {
		return value, err
	}
	x, ok := parseIndex(value)
	if !ok {
		return "", errors.New("the entry is damaged")
	}
	var b strings.Builder
	for i := range x.count {
		part, err := p.backend.get(partID(id, x.slot, i))
		if err != nil {
			return "", fmt.Errorf("part %d of %d: %w", i+1, x.count, notMissing(err))
		}
		b.WriteString(part)
	}
	if checksum(b.String()) != x.sum {
		return "", errors.New("the parts do not match")
	}
	return b.String(), nil
}

// notMissing: a missing part is damage, not an id without a secret.
func notMissing(err error) error {
	if errors.Is(err, errNotFound) {
		return errors.New("missing")
	}
	return err
}

func (p parts) set(id, secret string) error {
	chunks := p.split(secret)
	if len(chunks) <= 1 && !strings.HasPrefix(secret, marker) {
		if err := p.backend.set(id, secret); err != nil {
			return err
		}
		p.clean(id, "a", 0)
		p.clean(id, "b", 0)
		return nil
	}
	slot, other, err := p.freeSlot(id)
	if err != nil {
		return err
	}
	for i, chunk := range chunks {
		if err := p.backend.set(partID(id, slot, i), chunk); err != nil {
			_ = p.removeParts(id, slot, 0)
			return err
		}
	}
	if err := p.backend.set(id, index{slot, len(chunks), checksum(secret)}.String()); err != nil {
		_ = p.removeParts(id, slot, 0)
		return err
	}
	p.clean(id, slot, len(chunks))
	p.clean(id, other, 0)
	return nil
}

// clean removes the parts of the value before. The new one is stored already,
// so a failure is only logged; the next value tries again.
func (p parts) clean(id, slot string, from int) {
	if err := p.removeParts(id, slot, from); err != nil {
		slog.Warn("could not remove the parts of an old secret", "id", id, "err", err)
	}
}

func (p parts) remove(id string) error {
	return errors.Join(p.backend.remove(id), p.removeParts(id, "a", 0), p.removeParts(id, "b", 0))
}

// freeSlot returns the slot that the current value does not use, and the other
// one. It reads the current value only when a crash left both in use: on macOS
// a value of an older version cannot be read without asking the user.
func (p parts) freeSlot(id string) (free, used string, err error) {
	a, err := p.backend.has(partID(id, "a", 0))
	if err != nil {
		return "", "", err
	}
	b, err := p.backend.has(partID(id, "b", 0))
	if err != nil {
		return "", "", err
	}
	if a && b {
		value, err := p.backend.get(id)
		if err != nil && !errors.Is(err, errNotFound) {
			return "", "", err
		}
		x, _ := parseIndex(value)
		a = x.slot == "a"
	}
	if a {
		return "b", "a", nil
	}
	return "a", "b", nil
}

// removeParts removes the entries of a slot from number from on, the last one
// first: stopped halfway, what is left still counts from 0 and is found again.
func (p parts) removeParts(id, slot string, from int) error {
	end := from
	for ; ; end++ {
		ok, err := p.backend.has(partID(id, slot, end))
		if err != nil {
			return err
		}
		if !ok {
			break
		}
	}
	for i := end - 1; i >= from; i-- {
		if err := p.backend.remove(partID(id, slot, i)); err != nil {
			return err
		}
	}
	return nil
}

// split cuts s between characters into pieces of at most p.max.
func (p parts) split(s string) []string {
	var chunks []string
	start, used := 0, 0
	for i, r := range s {
		n := p.size(r)
		if used+n > p.max {
			chunks = append(chunks, s[start:i])
			start, used = i, 0
		}
		used += n
	}
	return append(chunks, s[start:])
}
