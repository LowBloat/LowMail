package cache

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
	_ "time/tzdata"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

func openTest(t *testing.T, path string, maxMB uint32) *Cache {
	t.Helper()
	c, err := Open(path, maxMB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func summary(uid uint32, subject, name, email string, date int64) model.MessageSummary {
	return model.MessageSummary{
		UID: uid, Folder: "INBOX", MessageID: model.Ptr(fmt.Sprintf("m%d@x", uid)), Subject: subject,
		From: []model.Address{model.NewAddress(name, email)}, To: []model.Address{model.NewAddress("Alice", "alice@lowmail.test")},
		Date: date, Size: 1000 * uid,
	}
}

// noon of a day in this computer's time.
func noon(day string) int64 {
	t, ok := dayStart(day, 0, time.Local)
	if !ok {
		panic(day)
	}
	return t + 12*3600*1000
}

func seeded(t *testing.T) *Cache {
	t.Helper()
	c := openTest(t, "", 100)
	a := summary(1, "Relatório mensal de vendas", "Ana Souza", "ana@empresa.com.br", noon("2026-01-05"))
	a.HasAttachments = true
	b := summary(2, "Re: almoço sexta", "Bruno", "bruno@example.org", noon("2026-02-10"))
	b.Flags = model.Flags{Seen: true, Keywords: []string{"$label_work"}}
	d := summary(3, "Fatura de março", "Banco", "faturas@banco.com", noon("2026-03-01"))
	d.Flags.Flagged = true
	check(t, c.PutSummaries("INBOX", 7, []model.MessageSummary{a, b, d}))
	return c
}

func (c *Cache) uidsWith(t *testing.T, filter model.Filter) []uint32 {
	t.Helper()
	validity, uids, ok, err := c.List("INBOX", model.DefaultSort(), &filter)
	if err != nil || !ok || validity == 0 {
		t.Fatal(validity, ok, err)
	}
	return uids
}

func query(q model.Query) model.Filter { return model.Filter{Query: &q} }

func text(value string) model.Query { return model.Query{Kind: model.QueryText, Value: value} }

func wantUIDs(t *testing.T, what string, got []uint32, want ...uint32) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func kept(t *testing.T, c *Cache, folder string, validity uint32) []uint32 {
	t.Helper()
	uids, err := c.UIDs(folder, validity)
	check(t, err)
	return uids
}

func TestSummariesFollowUIDValidity(t *testing.T) {
	c := seeded(t)
	state := func(want FolderState) {
		t.Helper()
		if got, ok, err := c.FolderState("INBOX"); got != want || !ok || err != nil {
			t.Errorf("%+v, %v, %v", got, ok, err)
		}
	}
	state(FolderState{UIDValidity: 7})
	get := func(validity uint32, uids ...uint32) map[uint32]model.MessageSummary {
		t.Helper()
		m, err := c.Summaries("INBOX", validity, uids)
		check(t, err)
		return m
	}
	if m := get(7, 1, 2, 9); len(m) != 2 {
		t.Errorf("%+v", m)
	}
	if m := get(8, 1); len(m) != 0 {
		t.Error("another UIDVALIDITY knows nothing")
	}
	check(t, c.SetModSeq("INBOX", 7, 1<<63+42))
	check(t, c.SetModSeq("INBOX", 8, 1))
	state(FolderState{UIDValidity: 7, ModSeq: 1<<63 + 42})

	// Flags change; the rest of a kept summary does not.
	check(t, c.SetFlags("INBOX", 7, map[uint32]model.Flags{1: {Seen: true}, 9: {}}))
	check(t, c.SetFlags("INBOX", 8, map[uint32]model.Flags{1: {}}))
	check(t, c.ChangeFlags("INBOX", []uint32{1, 9}, func(f *model.Flags) { f.Flagged = true }))
	again := summary(2, "Another subject", "X", "x@x.com", 1)
	again.Snooze = &model.SnoozeMark{Until: 1}
	check(t, c.PutSummaries("INBOX", 7, []model.MessageSummary{again}))
	m := get(7, 1, 2)
	if s := m[1]; !s.Flags.Seen || !s.Flags.Flagged || s.Subject != "Relatório mensal de vendas" {
		t.Errorf("%+v", s)
	}
	if s := m[2]; s.Flags.Seen || s.Flags.Keywords != nil || s.Subject != "Re: almoço sexta" {
		t.Errorf("%+v", s)
	}

	// Removed and retained.
	check(t, c.Retain("INBOX", 8, nil))
	check(t, c.Retain("INBOX", 7, []uint32{1, 3}))
	wantUIDs(t, "retained", kept(t, c, "INBOX", 7), 1, 3)
	check(t, c.Remove("INBOX", []uint32{3, 9}))
	wantUIDs(t, "removed", kept(t, c, "INBOX", 7), 1)
	wantUIDs(t, "the index forgets removed messages", c.uidsWith(t, query(text("fatura"))))

	// A new UIDVALIDITY starts the folder over.
	check(t, c.PutSummaries("INBOX", 8, []model.MessageSummary{summary(5, "Novo", "X", "x@x.com", noon("2026-04-01"))}))
	wantUIDs(t, "started over", kept(t, c, "INBOX", 8), 5)
	state(FolderState{UIDValidity: 8})
	wantUIDs(t, "old words", c.uidsWith(t, query(text("relatório"))))
	check(t, c.ResetFolder("INBOX", 9))
	wantUIDs(t, "reset", kept(t, c, "INBOX", 9))
	check(t, c.ForgetFolders("INBOX"))
	if _, _, ok, err := c.List("INBOX", model.DefaultSort(), &model.Filter{}); ok || err != nil {
		t.Error("forgotten", ok, err)
	}
	if _, ok, err := c.FolderState("INBOX"); ok || err != nil {
		t.Error("forgotten", ok, err)
	}
	check(t, c.PutSummaries("INBOX", 0, []model.MessageSummary{again}))
	if _, ok, _ := c.FolderState("INBOX"); ok {
		t.Error("a folder without UIDVALIDITY is not kept")
	}
}

func TestSummariesComeBackWhole(t *testing.T) {
	c := openTest(t, "", 100)
	s := summary(4, "a\xffb \x00c", "", "ana@example.com", -5)
	s.Cc = []model.Address{model.NewAddress("C", "c@example.com")}
	s.Flags = model.Flags{Seen: true, Draft: true, Junk: true, Forwarded: true, Keywords: []string{"$A", "b"}}
	s.References, s.InReplyTo, s.Priority, s.ListUnsubscribe = []string{"1@x", "2@x"}, model.Ptr("2@x"), model.PriorityHigh, true
	s.Snooze = &model.SnoozeMark{Until: 9}
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{s}))
	m, err := c.Summaries("INBOX", 1, []uint32{4})
	check(t, err)
	s.Subject, s.Snooze = "a\uFFFDb \x00c", nil
	if !reflect.DeepEqual(m[4], s) {
		t.Errorf("got %+v\nwant %+v", m[4], s)
	}
}

func TestListsSortAndFilter(t *testing.T) {
	c := seeded(t)
	wantUIDs(t, "newest first", c.uidsWith(t, model.Filter{}), 3, 2, 1)
	for _, s := range []struct {
		order model.Sort
		want  []uint32
	}{
		{model.Sort{Field: model.SortDate}, []uint32{1, 2, 3}},
		{model.Sort{Field: model.SortArrival, Descending: true}, []uint32{3, 2, 1}},
		{model.Sort{Field: model.SortSize}, []uint32{1, 2, 3}},
		{model.Sort{Field: model.SortFrom}, []uint32{1, 3, 2}},
		{model.Sort{Field: model.SortTo}, []uint32{3, 2, 1}},
		{model.Sort{Field: model.SortSubject}, []uint32{2, 3, 1}},
	} {
		_, uids, _, err := c.List("INBOX", s.order, &model.Filter{})
		check(t, err)
		wantUIDs(t, s.order.Field.String(), uids, s.want...)
	}
	// The lower case of the rows already kept: İ keeps its dot, ς ends a word.
	for name, want := range map[string]string{"İpek": "i\u0307pek", "ΝΙΚΟΣ": "νικος"} {
		if got := firstPerson([]model.Address{model.NewAddress(name, "x@x.com")}); got != want {
			t.Errorf("%s sorts as %q, want %q", name, got, want)
		}
	}
	day := model.Ptr("2026-02-10")
	wantUIDs(t, "unread", c.uidsWith(t, model.Filter{Unread: true}), 3, 1)
	wantUIDs(t, "flagged", c.uidsWith(t, model.Filter{Flagged: true}), 3)
	wantUIDs(t, "answered", c.uidsWith(t, model.Filter{Answered: true}))
	wantUIDs(t, "unanswered", c.uidsWith(t, model.Filter{Unanswered: true}), 3, 2, 1)
	wantUIDs(t, "since", c.uidsWith(t, model.Filter{Since: day}), 3, 2)
	wantUIDs(t, "before, inclusive", c.uidsWith(t, model.Filter{Before: day}), 2, 1)
	wantUIDs(t, "not a day", c.uidsWith(t, model.Filter{Before: model.Ptr("soon")}), 3, 2, 1)
	wantUIDs(t, "larger", c.uidsWith(t, model.Filter{Larger: model.Ptr[uint32](1500)}), 3, 2)
	if _, _, ok, err := c.List("Sent", model.DefaultSort(), &model.Filter{}); ok || err != nil {
		t.Error("a folder that is not kept", ok, err)
	}
	// Marked for deletion: not listed.
	check(t, c.ChangeFlags("INBOX", []uint32{2}, func(f *model.Flags) { f.Deleted = true }))
	wantUIDs(t, "deleted", c.uidsWith(t, model.Filter{}), 3, 1)
}

func TestFullTextQueries(t *testing.T) {
	c := seeded(t)
	term := func(kind model.QueryKind, value string) model.Query { return model.Query{Kind: kind, Value: value} }
	on := func(kind model.QueryKind, date string) model.Query { return model.Query{Kind: kind, Date: date} }
	bytes := func(kind model.QueryKind, n uint64) model.Query { return model.Query{Kind: kind, Bytes: n} }
	read, alice := model.Query{Kind: model.QueryRead}, term(model.QueryTo, "alice")
	for _, q := range []struct {
		what  string
		query model.Query
		want  []uint32
	}{
		// Words, prefixes, accents and case.
		{"a prefix", text("relat"), []uint32{1}},
		{"accents are ignored", text("MARCO"), []uint32{3}},
		{"an address", text("ana@empresa.com.br"), []uint32{1}},
		{"no such word", text("inexistente"), nil},
		// Scopes and operators.
		{"from", term(model.QueryFrom, "bruno"), []uint32{2}},
		{"subject", term(model.QuerySubject, "bruno"), nil},
		{"to", alice, []uint32{3, 2, 1}},
		{"cc", term(model.QueryCc, "alice"), []uint32{3, 2, 1}},
		{"or", model.Query{Kind: model.QueryOr, Terms: []model.Query{text("fatura"), text("almoço")}}, []uint32{3, 2}},
		{"and not", model.Query{Kind: model.QueryAnd, Terms: []model.Query{alice, {Kind: model.QueryNot, Term: &read}}}, []uint32{3, 1}},
		{"empty and", model.Query{Kind: model.QueryAnd}, []uint32{3, 2, 1}},
		{"empty or", model.Query{Kind: model.QueryOr}, nil},
		{"attachment", model.Query{Kind: model.QueryHasAttachment}, []uint32{1}},
		{"unread", model.Query{Kind: model.QueryUnread}, []uint32{3, 1}},
		{"flagged", model.Query{Kind: model.QueryFlagged}, []uint32{3}},
		{"unflagged", model.Query{Kind: model.QueryUnflagged}, []uint32{2, 1}},
		{"answered", model.Query{Kind: model.QueryAnswered}, nil},
		{"unanswered", model.Query{Kind: model.QueryUnanswered}, []uint32{3, 2, 1}},
		{"keyword", term(model.QueryKeyword, "$Label_Work"), []uint32{2}},
		{"part of a keyword", term(model.QueryKeyword, "$label"), nil},
		{"on", on(model.QueryOn, "2026-02-10"), []uint32{2}},
		{"after", on(model.QueryAfter, "2026-02-11"), []uint32{3}},
		{"before", on(model.QueryBefore, "2026-02-10"), []uint32{1}},
		{"not a day", on(model.QueryOn, "2026-02-31"), nil},
		{"smaller", bytes(model.QuerySmaller, 2500), []uint32{2, 1}},
		{"larger", bytes(model.QueryLarger, 1<<64-1), nil},
		// What a user may type cannot break the query.
		{"a quote", text(`"quoted`), nil},
		{"operators of the index", text(`relat* OR "fatura" NEAR(x) {body} : -^`), nil},
		{"a NUL", text("relat\x00orio"), nil},
		{"invalid text", text("relat\xff"), []uint32{1}},
		{"no words: nothing to narrow", text("@"), []uint32{3, 2, 1}},
		{"nor here", text(""), []uint32{3, 2, 1}},
		// The body only once its text is indexed.
		{"body", term(model.QueryBody, "planilha"), nil},
	} {
		wantUIDs(t, q.what, c.uidsWith(t, query(q.query)), q.want...)
	}
	wantUIDs(t, "sender names", c.uidsWith(t, model.Filter{Text: " souza "}), 1)
	if c.HasText("INBOX", 1) {
		t.Error("no text yet")
	}
	check(t, c.SetText("INBOX", 7, 1, "Segue a planilha com os números."))
	check(t, c.SetText("INBOX", 7, 99, "nobody"))
	check(t, c.SetText("INBOX", 8, 2, "planilha"))
	if !c.HasText("INBOX", 1) || c.HasText("INBOX", 2) || c.HasText("INBOX", 99) {
		t.Error("has text")
	}
	wantUIDs(t, "body", c.uidsWith(t, query(term(model.QueryBody, "planilha"))), 1)
	wantUIDs(t, "everything", c.uidsWith(t, model.Filter{Text: "planilha", Scope: model.ScopeEverything}), 1)
	wantUIDs(t, "headers", c.uidsWith(t, model.Filter{Text: "planilha", Scope: model.ScopeHeaders}))
	// Only the beginning of a long body, cut between characters.
	check(t, c.SetText("INBOX", 7, 3, strings.Repeat("çx", maxText/3)+" fim"))
	wantUIDs(t, "the end of a long body", c.uidsWith(t, query(term(model.QueryBody, "fim"))))

	// Every folder, newest first.
	old := summary(9, "Fatura antiga", "Banco", "faturas@banco.com", noon("2025-01-01"))
	check(t, c.PutSummaries("Archive", 3, []model.MessageSummary{old}))
	bills := query(text("fatura"))
	search := func(what string, items []model.MessageSummary, err error, want ...uint32) {
		t.Helper()
		check(t, err)
		var uids []uint32
		for _, m := range items {
			uids = append(uids, m.UID)
		}
		wantUIDs(t, what, uids, want...)
	}
	items, err := c.SearchAll(&bills, 10)
	search("all folders", items, err, 3, 9)
	items, err = c.Search([]string{"Archive", "Nowhere"}, &bills, 10)
	search("some folders", items, err, 9)
	items, err = c.Search(nil, &bills, 10)
	search("no folders", items, err)
	items, err = c.SearchAll(&bills, 1)
	search("limit", items, err, 3)
}

func TestDayStart(t *testing.T) {
	for _, c := range []struct {
		zone, day string
		days      int
		want      string
	}{
		{"UTC", " 2026-1-05 ", 0, "2026-01-05T00:00:00Z"},
		{"UTC", "2026-12-31", 1, "2027-01-01T00:00:00Z"},
		{"Asia/Kolkata", "2026-02-28", 1, "2026-03-01T00:00:00+05:30"},
		// Midnight was skipped: the day began at one.
		{"America/Sao_Paulo", "2017-10-15", 0, "2017-10-15T01:00:00-02:00"},
		{"America/Sao_Paulo", "2017-10-14", 1, "2017-10-15T01:00:00-02:00"},
		// The day before had 23:00 twice.
		{"America/Sao_Paulo", "2018-02-18", 0, "2018-02-18T00:00:00-03:00"},
		// Midnight happened twice: the first one.
		{"America/Havana", "2025-11-02", 0, "2025-11-02T00:00:00-04:00"},
		{"Europe/Lisbon", "2026-03-29", 1, "2026-03-30T00:00:00+01:00"},
		// A whole day skipped (Samoa changed sides of the date line).
		{"Pacific/Apia", "2011-12-30", 0, "2011-12-31T00:00:00+14:00"},
	} {
		zone, err := time.LoadLocation(c.zone)
		check(t, err)
		got, ok := dayStart(c.day, c.days, zone)
		if s := time.UnixMilli(got).In(zone).Format(time.RFC3339); !ok || s != c.want {
			t.Errorf("%s %s+%d: got %s, want %s", c.zone, c.day, c.days, s, c.want)
		}
	}
	for _, bad := range []string{"", "2026", "2026-13-01", "2026-02-30", "01/02/2026", "2026-01-01T00:00"} {
		if _, ok := dayStart(bad, 0, time.UTC); ok {
			t.Errorf("%q is not a day", bad)
		}
	}
}

func TestBodiesAreEvictedLeastRecentlyUsedFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 1 MB: bodies of 200 KB, at most a quarter of the limit each.
		c := openTest(t, "", 1)
		var items []model.MessageSummary
		for uid := range uint32(8) {
			items = append(items, summary(uid+1, "x", "A", "a@a.com", int64(uid)))
		}
		check(t, c.PutSummaries("INBOX", 1, items))
		body := bytes.Repeat([]byte("x"), 200<<10)
		put := func(uid uint32, raw []byte) {
			t.Helper()
			check(t, c.PutBody("INBOX", 1, uid, raw))
			time.Sleep(3 * time.Millisecond)
		}
		has := func(uid uint32) bool {
			t.Helper()
			raw, ok, err := c.Body("INBOX", 1, uid)
			check(t, err)
			if ok && !bytes.Equal(raw, body) {
				t.Error("another body came back")
			}
			return ok
		}
		for uid := range uint32(4) {
			put(uid+1, body)
		}
		// Reading 1 makes it the most recently used.
		if !has(1) {
			t.Error("1 is saved")
		}
		time.Sleep(3 * time.Millisecond)
		put(5, body)
		put(6, body)
		// Six bodies pass the limit: the least recently used one goes (2).
		var saved []uint32
		for uid := range uint32(6) {
			if has(uid + 1) {
				saved = append(saved, uid+1)
			}
		}
		wantUIDs(t, "saved", saved, 1, 3, 4, 5, 6)
		usage := func() Usage {
			t.Helper()
			u, err := c.Usage()
			check(t, err)
			return u
		}
		if u := usage(); u.Messages != 8 || u.Bodies != 5 || u.BodyBytes != 1000<<10 || u.UsedBytes < u.BodyBytes {
			t.Errorf("%+v", u)
		}
		// The size of a body is known without reading it, as the column size
		// (which comes after it in the row) is not.
		check(t, c.do(func(q *sqlite.Conn) error {
			_, err := q.Exec("UPDATE bodies SET size = 0")
			return err
		}))
		if u := usage(); u.BodyBytes != 1000<<10 {
			t.Errorf("%+v", u)
		}
		// Too large for the limit: not kept. Unknown message or folder: not kept.
		put(7, bytes.Repeat([]byte("y"), 300<<10))
		put(99, []byte("tiny"))
		check(t, c.PutBody("INBOX", 2, 7, []byte("tiny")))
		if has(7) || has(99) {
			t.Error("kept")
		}
		if _, ok, _ := c.Body("INBOX", 2, 1); ok {
			t.Error("another UIDVALIDITY")
		}
		// A smaller limit evicts at once; removing a message drops its body.
		c.SetMaxMB(0)
		if u := usage(); u.Bodies != 0 {
			t.Errorf("%+v", u)
		}
		c.SetMaxMB(1)
		put(8, []byte("hello"))
		check(t, c.Remove("INBOX", []uint32{8}))
		if u := usage(); u.Bodies != 0 || u.Messages != 7 {
			t.Errorf("%+v", u)
		}
	})
}

func TestValuesAndClear(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	c := openTest(t, path, 1)
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "segredo", "A", "a@a.com", 1)}))
	check(t, c.PutBody("INBOX", 1, 1, []byte("segredo do corpo")))
	check(t, c.SetText("INBOX", 1, 1, "segredo indexado"))
	check(t, c.SetValue("folders", []string{"INBOX"}))
	check(t, c.SetValue("folders", []string{"INBOX", "Sent"}))
	if v, ok := c.Value[[]string]("folders"); !ok || len(v) != 2 {
		t.Error(v, ok)
	}
	if _, ok := c.Value[int]("folders"); ok {
		t.Error("a value of another shape")
	}
	check(t, c.Clear())
	if u, err := c.Usage(); err != nil || u.Messages != 0 || u.Bodies != 0 {
		t.Errorf("%+v, %v", u, err)
	}
	if _, ok := c.Value[[]string]("folders"); ok {
		t.Error("the value was kept")
	}
	// Nothing of the mail is left in the files, even before they close.
	for _, suffix := range []string{"", "-wal"} {
		raw, err := os.ReadFile(path + suffix)
		check(t, err)
		if bytes.Contains(raw, []byte("segredo")) {
			t.Errorf("mail is left in the file%s", suffix)
		}
	}
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "de novo", "A", "a@a.com", 1)}))
	wantUIDs(t, "usable once cleared", c.uidsWith(t, query(text("novo"))), 1)
}

func TestFilesPerOwner(t *testing.T) {
	dir := t.TempDir()
	a, b := FileFor(dir, "Ana@Example.com"), FileFor(dir, "../../etc/passwd")
	if !strings.HasPrefix(filepath.Base(a), "ana@example.com-") {
		t.Error(a)
	}
	if filepath.Dir(b) != dir {
		t.Error("names never leave the folder", b)
	}
	if FileFor(dir, "a/b") == FileFor(dir, "a_b") {
		t.Error("two owners share a file")
	}
	// The names of the files users already have.
	for owner, want := range map[string]string{
		"":       "-cbf29ce484222325.db",
		"foobar": "foobar-85944171f73967e8.db",
	} {
		if got := filepath.Base(FileFor(dir, owner)); got != want {
			t.Errorf("%q: %s, want %s", owner, got, want)
		}
	}
	for owner, want := range map[string]string{
		"İ é\u212Aß~@.-_9":        "i___k__@.-_9-",
		strings.Repeat("Ab", 100): strings.Repeat("ab", 32) + "-",
	} {
		if got := filepath.Base(FileFor(dir, owner)); !strings.HasPrefix(got, want) || len(got) != len(want)+len("0123456789abcdef.db") {
			t.Errorf("%q: %s", owner, got)
		}
	}

	c := openTest(t, a, 10)
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "kept", "A", "a@a.com", 1)}))
	check(t, c.Close())
	if _, err := c.UIDs("INBOX", 1); !apperr.Is(err, apperr.Internal) || err.Error() != "The local copy of the mail could not be read." {
		t.Error("once closed:", err)
	}
	// Reopened: still there.
	c = openTest(t, a, 10)
	wantUIDs(t, "reopened", kept(t, c, "INBOX", 1), 1)
	// A damaged file starts again.
	check(t, os.WriteFile(b, []byte("not a database"), 0o600))
	d := openTest(t, b, 10)
	wantUIDs(t, "damaged", kept(t, d, "INBOX", 1))
	check(t, d.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "x", "A", "a@a.com", 1)}))
	// Closed, the files can go.
	check(t, c.Close())
	RemoveFiles(dir, "Ana@Example.com")
	check(t, d.Close())
	RemoveFiles(dir, "../../etc/passwd")
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("left behind:", left)
	}
	if _, err := Open(filepath.Join(dir, "\x00", "x.db"), 1); err == nil || err.Error() != "Could not create the cache folder." {
		t.Error(err)
	}
}

// The damage of a file may be anywhere in it, and show only when that part is
// read. Another session of the account goes on with the same file.
func TestDamageFoundLaterStartsAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	for name, use := range map[string]func(c *Cache) error{
		"read": func(c *Cache) error {
			_, _, _, err := c.List("INBOX", model.DefaultSort(), &model.Filter{})
			return err
		},
		"clear": (*Cache).Clear,
	} {
		c := openTest(t, path, 10)
		items := make([]model.MessageSummary, 200)
		for i := range items {
			items[i] = summary(uint32(i+1), strings.Repeat("assunto ", 20), "A", "a@a.com", int64(i))
		}
		check(t, c.PutSummaries("INBOX", 1, items))
		check(t, c.Close())
		data, err := os.ReadFile(path)
		check(t, err)
		// The first pages hold the schema and the version.
		for i := 20 * 4096; i < len(data); i++ {
			data[i] ^= 0x5a
		}
		check(t, os.WriteFile(path, data, 0o600))

		c = openTest(t, path, 10)
		other := openTest(t, path, 10)
		if err := use(c); name == "clear" && err != nil || name == "read" && !apperr.Is(err, apperr.Internal) {
			t.Errorf("%s: %v", name, err)
		}
		if _, ok, err := c.FolderState("INBOX"); ok || err != nil {
			t.Errorf("%s: not started again: %v, %v", name, ok, err)
		}
		check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "novo", "A", "a@a.com", 1)}))
		wantUIDs(t, name, other.uidsWith(t, query(text("novo"))), 1)
		check(t, other.Close())
		check(t, c.Close())
		sqlite.RemoveFiles(path)
	}
}

// Two sessions of an account on the web server share a file.
func TestACopyInUseIsNotStartedAgain(t *testing.T) {
	defer func(before string) { pragmas = before }(pragmas)
	pragmas += "PRAGMA busy_timeout = 20;"
	path := filepath.Join(t.TempDir(), "x.db")
	c := openTest(t, path, 10)
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "x", "A", "a@a.com", 1)}))
	check(t, c.tx(func(*sqlite.Conn) error {
		if _, err := Open(path, 10); !apperr.Is(err, apperr.Internal) {
			t.Error("opened while another connection writes:", err)
		}
		return nil
	}))
	d := openTest(t, path, 10)
	wantUIDs(t, "the first session", kept(t, c, "INBOX", 1), 1)
	wantUIDs(t, "the second", kept(t, d, "INBOX", 1), 1)

	// Cleared by one of them, both go on.
	wantUIDs(t, "found", d.uidsWith(t, query(text("x"))), 1)
	check(t, c.Clear())
	if _, ok, err := d.FolderState("INBOX"); ok || err != nil {
		t.Error("cleared for both", ok, err)
	}
	for uid, session := range []*Cache{c, d} {
		uid := uint32(uid + 2)
		check(t, session.PutSummaries("INBOX", 1, []model.MessageSummary{summary(uid, "x", "A", "a@a.com", int64(uid))}))
	}
	wantUIDs(t, "the first session, cleared", c.uidsWith(t, query(text("x"))), 3, 2)
	wantUIDs(t, "the second, cleared", d.uidsWith(t, query(text("x"))), 3, 2)
}

func TestAnotherVersionStartsAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	c := openTest(t, path, 10)
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "x", "A", "a@a.com", 1)}))
	check(t, c.do(func(q *sqlite.Conn) error {
		return q.Script("UPDATE meta SET value = '0'; DROP TABLE search; CREATE TABLE search (old)")
	}))
	check(t, c.Close())
	c = openTest(t, path, 10)
	if _, ok, err := c.FolderState("INBOX"); ok || err != nil {
		t.Error("another version's rows were kept", err)
	}
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "novo", "A", "a@a.com", 1)}))
	wantUIDs(t, "search", c.uidsWith(t, query(text("novo"))), 1)
}

func TestTooManyMessages(t *testing.T) {
	c := openTest(t, "", 10)
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(1, "oldest", "A", "a@a.com", 1), summary(2, "old", "A", "a@a.com", 2)}))
	check(t, c.tx(func(q *sqlite.Conn) error {
		_, err := q.Exec(`INSERT INTO messages (folder, uid, date, size, seen, flagged, answered, deleted, has_files, keywords,
				sort_from, sort_to, sort_subject, flags, summary)
			WITH RECURSIVE n (i) AS (SELECT 10 UNION ALL SELECT i + 1 FROM n WHERE i < ?1 + 9)
			SELECT 'Bulk', i, i, 0, 0, 0, 0, 0, 0, ' ', '', '', '', '{}', '{}' FROM n`, maxMessages-1)
		return err
	}))
	check(t, c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(3, "new", "A", "a@a.com", 1<<40)}))
	if u, err := c.Usage(); err != nil || u.Messages != maxMessages {
		t.Error(u.Messages, err)
	}
	wantUIDs(t, "the oldest went", kept(t, c, "INBOX", 1), 3)
	wantUIDs(t, "from the index too", c.uidsWith(t, query(text("old"))))
}

func TestManyGoroutines(t *testing.T) {
	c := openTest(t, filepath.Join(t.TempDir(), "x.db"), 10)
	var wg sync.WaitGroup
	for i := range uint32(8) {
		wg.Go(func() {
			for j := range uint32(10) {
				uid := i*10 + j + 1
				if err := c.PutSummaries("INBOX", 1, []model.MessageSummary{summary(uid, "assunto", "A", "a@a.com", int64(uid))}); err != nil {
					t.Error(err)
				}
				if err := c.PutBody("INBOX", 1, uid, []byte("body")); err != nil {
					t.Error(err)
				}
				if items, err := c.SearchAll(&model.Filter{Text: "assunto"}, 100); err != nil || len(items) == 0 {
					t.Error(len(items), err)
				}
			}
		})
	}
	wg.Wait()
	if u, _ := c.Usage(); u.Messages != 80 || u.Bodies != 80 {
		t.Errorf("%+v", u)
	}
}

func TestSettingsAndStatus(t *testing.T) {
	for text, want := range map[string]uint32{
		`{}`: DefaultMaxMB, `{"enabled":true,"maxMb":1}`: MinMaxMB, `{"maxMb":900}`: 900, `{"maxMb":4000000000}`: MaxMaxMB,
	} {
		var s Settings
		if err := json.Unmarshal([]byte(text), &s); err != nil || s.Limit() != want {
			t.Errorf("%s: %d, %v", text, s.Limit(), err)
		}
	}
	for want, v := range map[string]any{
		`{"enabled":null,"maxMb":null}`: Settings{},
		`{"available":true,"enabled":false,"maxMb":500,"usedBytes":1,"messages":2,"bodies":3,"bodyBytes":4,"wipedOnClose":false,"offline":true}`: Status{
			Available: true, MaxMB: 500, Usage: Usage{UsedBytes: 1, Messages: 2, Bodies: 3, BodyBytes: 4}, Offline: true,
		},
	} {
		if got, err := json.Marshal(v); err != nil || string(got) != want {
			t.Errorf("got %s, %v", got, err)
		}
	}
}
