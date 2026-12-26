package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// memory is a store whose entries hold at most max characters. It fails after
// left more writes, as if LowMail had stopped there; -1 never fails.
type memory struct {
	entries map[string]string
	max     int
	left    int
	reads   int
}

var errStopped = errors.New("stopped")

func (m *memory) get(id string) (string, error) {
	m.reads++
	v, ok := m.entries[id]
	if !ok {
		return "", errNotFound
	}
	return v, nil
}

func (m *memory) has(id string) (bool, error) { _, ok := m.entries[id]; return ok, nil }

func (m *memory) write() error {
	if m.left == 0 {
		return errStopped
	}
	m.left--
	return nil
}

func (m *memory) set(id, secret string) error {
	if utf8.RuneCountInString(secret) > m.max {
		return errors.New("too long")
	}
	if err := m.write(); err != nil {
		return err
	}
	m.entries[id] = secret
	return nil
}

func (m *memory) remove(id string) error {
	if err := m.write(); err != nil {
		return err
	}
	delete(m.entries, id)
	return nil
}

func newParts() (parts, *memory) {
	m := &memory{entries: map[string]string{}, max: 40, left: -1}
	return parts{backend: m, max: m.max, size: func(rune) int { return 1 }}, m
}

func TestParts(t *testing.T) {
	p, m := newParts()
	long := strings.Repeat("0123456789", 13)
	for _, c := range []struct {
		value   string
		entries int
	}{
		{"short", 1}, {strings.Repeat("é", 40), 1}, {strings.Repeat("é", 41), 3}, {long, 5}, {long + long, 8}, {long, 5},
		{marker + "parts:a:1:00", 2}, {"", 1}, {strings.Repeat("y", 80), 3},
	} {
		if err := p.set("id", c.value); err != nil {
			t.Fatal(err)
		}
		if got, err := p.get("id"); err != nil || got != c.value {
			t.Fatalf("got %q, %v; want %q", got, err, c.value)
		}
		if len(m.entries) != c.entries {
			t.Fatalf("%d characters in %d entries, want %d: %q", utf8.RuneCountInString(c.value), len(m.entries), c.entries, m.entries)
		}
		if c.entries == 1 && m.entries["id"] != c.value {
			t.Fatalf("a short value was changed: %q", m.entries["id"])
		}
	}
	if err := p.set("id", long); err != nil {
		t.Fatal(err)
	}
	if err := p.set("other", long); err != nil {
		t.Fatal(err)
	}
	if err := p.remove("id"); err != nil || len(m.entries) != 5 {
		t.Fatalf("removed: %v, %d entries left", err, len(m.entries))
	}
	if _, err := p.get("id"); !errors.Is(err, errNotFound) {
		t.Fatalf("got %v", err)
	}
	if got, err := p.get("other"); err != nil || got != long {
		t.Fatalf("other: %q, %v", got, err)
	}
}

// Wherever writing stops, what is read next is the old value or the new one,
// and the next write leaves nothing behind.
func TestPartsSurviveACrash(t *testing.T) {
	value := func(c string, n int) string { return strings.Repeat(c, n) }
	for _, from := range []string{value("a", 10), value("b", 100), value("c", 200)} {
		for _, to := range []string{value("d", 10), value("e", 90), value("f", 300)} {
			for stop := 0; ; stop++ {
				p, m := newParts()
				// Twice, so that the value is in slot b as well.
				for range 1 + stop%2 {
					if err := p.set("id", from); err != nil {
						t.Fatal(err)
					}
				}
				m.left = stop
				err := p.set("id", to)
				finished := m.left > 0
				m.left = -1
				got, gerr := p.get("id")
				if gerr != nil || got != from && got != to || err == nil && got != to {
					t.Fatalf("%d to %d characters, stopped at write %d: %v, then %.5q (%d), %v", len(from), len(to), stop, err, got, len(got), gerr)
				}
				if err := p.set("id", to); err != nil {
					t.Fatal(err)
				}
				if got, err := p.get("id"); err != nil || got != to {
					t.Fatalf("after the next write: %.5q, %v", got, err)
				}
				if want := len(p.split(to)); want > 1 && len(m.entries) != want+1 || want == 1 && len(m.entries) != 1 {
					t.Fatalf("%d to %d characters, stopped at write %d: %d entries left", len(from), len(to), stop, len(m.entries))
				}
				if finished {
					break
				}
			}
		}
	}
}

func TestDamagedParts(t *testing.T) {
	long := strings.Repeat("x", 100)
	for name, damage := range map[string]func(map[string]string){
		"missing": func(e map[string]string) { delete(e, "id#a-1") },
		"changed": func(e map[string]string) { e["id#a-1"] = "y" },
		"index":   func(e map[string]string) { e["id"] = marker + "parts:a:x" },
	} {
		p, m := newParts()
		if err := p.set("id", long); err != nil {
			t.Fatal(err)
		}
		damage(m.entries)
		if got, err := p.get("id"); err == nil || errors.Is(err, errNotFound) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		if err := p.set("id", long); err != nil {
			t.Fatal(err)
		}
		if got, err := p.get("id"); err != nil || got != long {
			t.Errorf("%s, saved again: %q, %v", name, got, err)
		}
	}
}

// Saving a password must not read the one before: macOS would ask the user.
func TestSetDoesNotRead(t *testing.T) {
	p, m := newParts()
	m.entries["id"] = "saved by 0.3.0"
	for _, v := range []string{"new", strings.Repeat("x", 100), strings.Repeat("y", 100), "new"} {
		if err := p.set("id", v); err != nil || m.reads != 0 {
			t.Fatalf("%v, %d reads", err, m.reads)
		}
	}
}

func TestStore(t *testing.T) {
	p, m := newParts()
	s := &Store{backend: p, failed: desktopFailed}
	if v, ok := s.Get("id"); ok || v != "" || s.Has("id") {
		t.Fatal("found in an empty store")
	}
	if err := s.Set("id", "x"); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Get("id"); !ok || v != "x" || !s.Has("id") {
		t.Fatalf("got %q, %v", v, ok)
	}
	m.left = 0
	err := s.Set("id", "y")
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Kind != apperr.Internal || e.Message != desktopFailed || e.Detail != "stopped" {
		t.Fatalf("got %#v", err)
	}
	m.left = -1
	s.Forget("id")
	s.Forget("id")
	if s.Has("id") {
		t.Fatal("still there")
	}
}

func TestIDs(t *testing.T) {
	if got := []string{PasswordID("a"), TokenID("a"), AIKeyID("a")}; fmt.Sprint(got) != "[a oauth-a ai-a]" {
		t.Fatal(got)
	}
}

func TestFolder(t *testing.T) {
	f := folder(filepath.Join(t.TempDir(), "secrets"))
	const id = "oauth-7f3a0c1e-0000-4000-8000-000000000000"
	if _, err := f.get(id); !errors.Is(err, errNotFound) {
		t.Fatalf("got %v", err)
	}
	for _, want := range []string{"secret", strings.Repeat("ação\n", 2000), ""} {
		if err := f.set(id, want); err != nil {
			t.Fatal(err)
		}
		if got, err := f.get(id); err != nil || got != want {
			t.Fatalf("got %.20q, %v", got, err)
		}
	}
	entries, err := os.ReadDir(string(f))
	if err != nil || len(entries) != 1 || entries[0].Name() != id {
		t.Fatalf("folder %v, %v", entries, err)
	}
	if info, err := entries[0].Info(); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, %v", info.Mode(), err)
	}
	if ok, err := f.has(id); !ok || err != nil {
		t.Fatalf("has: %v, %v", ok, err)
	}
	for range 2 {
		if err := f.remove(id); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := f.has(id); ok || err != nil {
		t.Fatalf("has: %v, %v", ok, err)
	}
	for _, bad := range []string{"", "../x", "a/b", `a\b`, ".new-1", "é"} {
		if err := f.set(bad, "x"); err == nil {
			t.Errorf("id %q accepted", bad)
		}
	}
	if err := folder("").set(id, "x"); err == nil {
		t.Error("saved without a folder")
	}
}
