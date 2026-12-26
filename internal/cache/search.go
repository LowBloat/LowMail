package cache

import (
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/store/sqlite"
)

// List is the UIDs of folder matching filter in sort order, from what is
// kept, with the folder's UIDVALIDITY; false when the folder is not kept.
func (c *Cache) List(folder string, order model.Sort, filter *model.Filter) (validity uint32, uids []uint32, ok bool, err error) {
	w := &where{}
	w.sql.WriteString("SELECT uid FROM messages WHERE folder = ? AND deleted = 0")
	w.args = append(w.args, folder)
	w.filter(filter)
	dir := " ASC"
	if order.Descending {
		dir = " DESC"
	}
	w.sql.WriteString(" ORDER BY ")
	switch order.Field {
	case model.SortArrival:
		w.sql.WriteString("uid" + dir)
	case model.SortFrom:
		w.sql.WriteString("sort_from" + dir + ", date DESC")
	case model.SortTo:
		w.sql.WriteString("sort_to" + dir + ", date DESC")
	case model.SortSubject:
		w.sql.WriteString("sort_subject" + dir + ", date DESC")
	case model.SortSize:
		w.sql.WriteString("size" + dir + ", uid" + dir)
	default:
		w.sql.WriteString("date" + dir + ", uid" + dir)
	}
	err = c.do(func(q *sqlite.Conn) error {
		if validity, ok, err = validityOf(q, folder); err != nil || !ok {
			return err
		}
		uids, err = q.All(sqlite.Uint32, w.sql.String(), w.args...)
		return err
	})
	return validity, uids, ok, err
}

// Search is the kept messages matching filter in folders, newest first, at
// most limit.
func (c *Cache) Search(folders []string, filter *model.Filter, limit int) ([]model.MessageSummary, error) {
	if len(folders) == 0 {
		return nil, nil
	}
	w := &where{}
	w.sql.WriteString(" AND folder IN (?" + strings.Repeat(",?", len(folders)-1) + ")")
	for _, f := range folders {
		w.args = append(w.args, f)
	}
	return c.search(w, filter, limit)
}

// SearchAll is Search in every folder kept.
func (c *Cache) SearchAll(filter *model.Filter, limit int) ([]model.MessageSummary, error) {
	return c.search(&where{}, filter, limit)
}

func (c *Cache) search(w *where, filter *model.Filter, limit int) (out []model.MessageSummary, err error) {
	w.filter(filter)
	w.args = append(w.args, limit)
	var rows []*model.MessageSummary
	err = c.do(func(q *sqlite.Conn) error {
		rows, err = q.All(readSummary, "SELECT summary, flags FROM messages WHERE deleted = 0"+w.sql.String()+
			" ORDER BY date DESC, id DESC LIMIT ?", w.args...)
		return err
	})
	for _, s := range rows {
		if s != nil {
			out = append(out, *s)
		}
	}
	return out, err
}

// where builds the condition of a query. The filter and the search operators
// (model.Query) become SQL over the kept rows: words through the FTS5 index,
// flags, dates and sizes through columns. Differences from the server's
// search (IMAP SEARCH), which stays the truth online:
//   - words match whole words and the start of words ("rel" finds
//     "relatório"), not any part of a word, and accents are ignored;
//   - the body is searched only in messages opened before (their text is
//     indexed then);
//   - cc: matches any recipient (To and Cc are indexed together);
//   - dates are the message's date in this computer's (or server's) time
//     zone.
type where struct {
	sql  strings.Builder
	args []any
}

// test adds a condition and its arguments.
func (w *where) test(sql string, args ...any) {
	w.sql.WriteString(sql)
	w.args = append(w.args, args...)
}

// columns are the index's columns a word is looked for in.
func columns(scope model.SearchScope) string {
	switch scope {
	case model.ScopeFrom:
		return "{sender} : "
	case model.ScopeTo:
		return "{recipients} : "
	case model.ScopeSubject:
		return "{subject} : "
	case model.ScopeBody:
		return "{body} : "
	case model.ScopeEverything:
		return ""
	}
	return "{subject sender recipients} : "
}

// text matches the rows whose columns of scope have the words of value, the
// last one as a prefix.
func (w *where) text(scope model.SearchScope, value string) {
	// Without a letter or digit there are no words: like the server's
	// substring search of punctuation, it does not narrow anything here.
	if !strings.ContainsFunc(value, func(c rune) bool {
		return unicode.In(c, unicode.Letter, unicode.Number, unicode.Other_Alphabetic)
	}) {
		w.test("1")
		return
	}
	w.test("id IN (SELECT rowid FROM search WHERE search MATCH ?)", columns(scope)+`"`+quoted.Replace(value)+`"*`)
}

// quoted escapes text inside quotes of an FTS5 query, which ends at a NUL.
var quoted = strings.NewReplacer(`"`, `""`, "\x00", " ")

func (w *where) filter(f *model.Filter) {
	and := func(sql string, args ...any) { w.test(" AND "+sql, args...) }
	if text := strings.TrimSpace(f.Text); text != "" {
		and("")
		w.text(f.Scope, text)
	}
	if f.Unread {
		and("seen = 0")
	}
	if f.Flagged {
		and("flagged = 1")
	}
	if f.Answered {
		and("answered = 1")
	}
	if f.Unanswered {
		and("answered = 0")
	}
	if f.Since != nil {
		if t, ok := dayStart(*f.Since, 0, time.Local); ok {
			and("date >= ?", t)
		}
	}
	if f.Before != nil {
		if t, ok := dayStart(*f.Before, 1, time.Local); ok {
			and("date < ?", t)
		}
	}
	if f.Larger != nil {
		and("size > ?", *f.Larger)
	}
	if f.Query != nil {
		and("")
		w.query(f.Query, f.Scope)
	}
}

// all adds the terms joined by op, or empty when there are none.
func (w *where) all(terms []model.Query, scope model.SearchScope, op, empty string) {
	if len(terms) == 0 {
		w.test(empty)
		return
	}
	w.test("(")
	for i := range terms {
		if i > 0 {
			w.test(op)
		}
		w.query(&terms[i], scope)
	}
	w.test(")")
}

func (w *where) query(q *model.Query, scope model.SearchScope) {
	size := int64(min(q.Bytes, math.MaxInt64))
	switch q.Kind {
	case model.QueryAnd:
		w.all(q.Terms, scope, " AND ", "1")
	case model.QueryOr:
		// An empty OR matches nothing, as on the server.
		w.all(q.Terms, scope, " OR ", "0")
	case model.QueryNot:
		w.test("NOT (")
		w.query(q.Term, scope)
		w.test(")")
	case model.QueryText:
		w.text(scope, q.Value)
	case model.QueryFrom:
		w.text(model.ScopeFrom, q.Value)
	case model.QueryTo, model.QueryCc:
		w.text(model.ScopeTo, q.Value)
	case model.QuerySubject:
		w.text(model.ScopeSubject, q.Value)
	case model.QueryBody:
		w.text(model.ScopeBody, q.Value)
	case model.QueryHasAttachment:
		w.test("has_files = 1")
	case model.QueryUnread:
		w.test("seen = 0")
	case model.QueryRead:
		w.test("seen = 1")
	case model.QueryFlagged:
		w.test("flagged = 1")
	case model.QueryUnflagged:
		w.test("flagged = 0")
	case model.QueryAnswered:
		w.test("answered = 1")
	case model.QueryUnanswered:
		w.test("answered = 0")
	case model.QueryBefore, model.QueryAfter, model.QueryOn:
		from, ok := dayStart(q.Date, 0, time.Local)
		to, okTo := dayStart(q.Date, 1, time.Local)
		switch {
		case !ok || !okTo:
			w.test("0")
		case q.Kind == model.QueryBefore:
			w.test("date < ?", from)
		case q.Kind == model.QueryAfter:
			w.test("date >= ?", from)
		default:
			w.test("(date >= ? AND date < ?)", from, to)
		}
	case model.QueryLarger:
		w.test("size > ?", size)
	case model.QuerySmaller:
		w.test("size < ?", size)
	case model.QueryKeyword:
		w.test("instr(keywords, ?) > 0", " "+strings.ToLower(q.Value)+" ")
	default:
		w.test("0")
	}
}

// dayStart is the first instant of a YYYY-MM-DD day, days later, in
// milliseconds; false when date is not one.
func dayStart(date string, days int, zone *time.Location) (int64, bool) {
	d, err := time.Parse("2006-1-2", strings.TrimSpace(date))
	if err != nil {
		return 0, false
	}
	d = d.AddDate(0, 0, days)
	// Searched for, as clocks that change at midnight show it twice or never.
	from := time.Date(d.Year(), d.Month(), d.Day()-1, 0, 0, 0, 0, zone)
	n := sort.Search(3*24*3600, func(n int) bool {
		t := from.Add(time.Duration(n) * time.Second)
		return !time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC).Before(d)
	})
	return from.Add(time.Duration(n) * time.Second).UnixMilli(), true
}
