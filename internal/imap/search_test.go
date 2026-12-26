package imap

import (
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
)

func and(terms ...model.Query) model.Query { return model.Query{Kind: model.QueryAnd, Terms: terms} }
func or(terms ...model.Query) model.Query  { return model.Query{Kind: model.QueryOr, Terms: terms} }
func not(term model.Query) model.Query     { return model.Query{Kind: model.QueryNot, Term: &term} }
func is(kind model.QueryKind) model.Query  { return model.Query{Kind: kind} }
func with(kind model.QueryKind, value string) model.Query {
	return model.Query{Kind: kind, Value: value}
}
func on(kind model.QueryKind, date string) model.Query { return model.Query{Kind: kind, Date: date} }
func size(kind model.QueryKind, bytes uint64) model.Query {
	return model.Query{Kind: kind, Bytes: bytes}
}
func query(q model.Query) *model.Filter { return &model.Filter{Query: &q} }

func criteria(t *testing.T, f *model.Filter, literals bool, want string, wantUTF8 bool) {
	t.Helper()
	if got, utf8 := buildCriteria(f, literals, approximateFiles); got != want || utf8 != wantUTF8 {
		t.Errorf("got  %q, %v\nwant %q, %v", got, utf8, want, wantUTF8)
	}
}

func TestCriteria(t *testing.T) {
	since, before, larger := "2026-03-01", "2026-12-31", uint32(2048)
	criteria(t, &model.Filter{}, true, "UNDELETED", false)
	criteria(t, &model.Filter{Text: "relatório", Unread: true, Since: &since}, true,
		"UNDELETED OR OR OR FROM {10+}\r\nrelatório TO {10+}\r\nrelatório CC {10+}\r\nrelatório SUBJECT {10+}\r\nrelatório UNSEEN SINCE 1-Mar-2026", true)
	criteria(t, &model.Filter{Text: ` say "hi" `, Scope: model.ScopeSubject}, false, `UNDELETED SUBJECT "say \"hi\""`, false)
	criteria(t, &model.Filter{Text: "ana", Scope: model.ScopeTo, Flagged: true, Answered: true, Unanswered: true, Before: &before, Larger: &larger}, false,
		`UNDELETED OR TO "ana" CC "ana" FLAGGED ANSWERED UNANSWERED BEFORE 1-Jan-2027 LARGER 2048`, false)
	criteria(t, &model.Filter{Text: "ana", Scope: model.ScopeFrom}, false, `UNDELETED FROM "ana"`, false)
	bad := "2026-02-30"
	criteria(t, &model.Filter{Since: &bad, Before: &bad}, false, "UNDELETED", false)
}

func TestCriteriaOfTerms(t *testing.T) {
	q := and(
		with(model.QueryFrom, "ana"),
		not(is(model.QueryRead)),
		on(model.QueryBefore, "2026-02-10"),
		on(model.QueryAfter, "2026-01-01"),
		on(model.QueryOn, "2026-01-05"),
		size(model.QueryLarger, 10*1024),
		size(model.QuerySmaller, 5*1024*1024),
		with(model.QueryCc, "bob"),
		with(model.QueryTo, "carla"),
		with(model.QuerySubject, "a b"),
		with(model.QueryBody, "x"),
		is(model.QueryFlagged),
		is(model.QueryUnflagged),
		is(model.QueryAnswered),
		is(model.QueryUnanswered),
		is(model.QueryUnread),
		with(model.QueryKeyword, "$label_work"),
		not(with(model.QueryKeyword, "$label_home")),
	)
	criteria(t, query(q), false,
		`UNDELETED FROM "ana" NOT SEEN BEFORE 10-Feb-2026 SINCE 1-Jan-2026 ON 5-Jan-2026 LARGER 10240 SMALLER 5242880 `+
			`CC "bob" TO "carla" SUBJECT "a b" BODY "x" FLAGGED UNFLAGGED ANSWERED UNANSWERED UNSEEN `+
			`KEYWORD $label_work NOT KEYWORD $label_home`, false)
	// Sizes are 32-bit numbers in IMAP.
	criteria(t, query(size(model.QueryLarger, 1<<40)), false, "UNDELETED LARGER 4294967295", false)
	// A keyword that is not an atom never reaches the server.
	bad := with(model.QueryKeyword, "x) UID 1:* (")
	if ValidateQuery(&bad) == nil {
		t.Error("a keyword that is not an atom is valid")
	}
	criteria(t, query(bad), false, "UNDELETED NOT ALL", false)
	// Nor does a date that is none.
	criteria(t, query(on(model.QueryAfter, "x")), false, "UNDELETED NOT ALL", false)
}

func TestCriteriaOfOrAndNot(t *testing.T) {
	// (from:a OR from:b OR subject:c) -(is:flagged is:unread)
	q := and(
		or(with(model.QueryFrom, "a"), with(model.QueryFrom, "b"), with(model.QuerySubject, "c")),
		not(and(is(model.QueryFlagged), is(model.QueryUnread))),
	)
	criteria(t, query(q), false, `UNDELETED OR FROM "a" OR FROM "b" SUBJECT "c" NOT (FLAGGED UNSEEN)`, false)
	// An operand of OR with several keys is grouped.
	criteria(t, query(or(and(is(model.QueryFlagged), is(model.QueryUnread)), is(model.QueryAnswered))), false,
		"UNDELETED OR (FLAGGED UNSEEN) ANSWERED", false)
	// Degenerate groups.
	criteria(t, query(or()), false, "UNDELETED NOT ALL", false)
	criteria(t, query(or(is(model.QueryFlagged))), false, "UNDELETED FLAGGED", false)
	criteria(t, query(not(and())), false, "UNDELETED NOT ALL", false)
	criteria(t, query(not(and(is(model.QueryFlagged)))), false, "UNDELETED NOT FLAGGED", false)
}

func TestCriteriaOfWords(t *testing.T) {
	word := with(model.QueryText, "olá mundo")
	criteria(t, &model.Filter{Scope: model.ScopeBody, Query: &word}, true, "UNDELETED BODY {10+}\r\nolá mundo", true)
	// Without LITERAL+, UTF-8 goes inside quotes; quotes and backslashes are
	// escaped, line breaks dropped.
	criteria(t, query(with(model.QuerySubject, "a\"b\\c\r\nd\x00")), true, `UNDELETED SUBJECT "a\"b\\cd"`, false)
	word = with(model.QueryText, "café")
	criteria(t, &model.Filter{Scope: model.ScopeEverything, Query: &word}, false, `UNDELETED TEXT "café"`, true)
	// LITERAL- takes no literal this long without waiting.
	long := strings.Repeat("é", 3000)
	criteria(t, &model.Filter{Text: long, Scope: model.ScopeBody}, true, `UNDELETED BODY "`+long+`"`, true)
}

func TestAttachmentCriteria(t *testing.T) {
	files := is(model.QueryHasAttachment)
	q := and(files, not(files))
	for _, c := range []struct {
		query *model.Query
		want  attachmentUse
	}{
		{&q, attachmentUse{topLevel: true, nested: true}},
		{&files, attachmentUse{topLevel: true}},
		{query(or(files, is(model.QueryFlagged))).Query, attachmentUse{nested: true}},
		{query(and(or(files))).Query, attachmentUse{nested: true}},
		{nil, attachmentUse{}},
	} {
		if got := findAttachmentUse(c.query); got != c.want {
			t.Errorf("%+v: %+v", c.query, got)
		}
	}
	criteria(t, query(q), false, "UNDELETED ("+attachmentCandidates+") NOT ("+attachmentCandidates+")", false)
	if got, _ := buildCriteria(query(q), false, noFiles); got != "UNDELETED NOT ALL NOT NOT ALL" {
		t.Errorf("without files: %s", got)
	}
	// Every top-level type but text is a candidate, also when its
	// parameters mention text/.
	want := `OR HEADER Content-Type "multipart/" OR HEADER Content-Type "application/" ` +
		`OR HEADER Content-Type "message/" NOT HEADER Content-Type "text/"`
	if attachmentCandidates != want {
		t.Errorf("candidates: %s", attachmentCandidates)
	}
}

func TestValidateQuery(t *testing.T) {
	deep := is(model.QueryFlagged)
	for range 40 {
		deep = not(deep)
	}
	var wide []model.Query
	for range 150 {
		wide = append(wide, is(model.QueryFlagged))
	}
	const complex = "The search is too complex. Use fewer terms."
	for _, c := range []struct {
		query model.Query
		want  string
	}{
		{on(model.QueryBefore, "2026-13-01"), "Invalid date in the search: 2026-13-01"},
		{on(model.QueryAfter, "2026-12-31"), ""},
		{with(model.QueryFrom, "  "), "A search term is empty."},
		{with(model.QueryBody, strings.Repeat("x", 2000)), "A search term is too long."},
		{with(model.QueryKeyword, "a b"), "Unknown label in the search."},
		{deep, complex},
		{and(wide...), complex},
		{and(or(is(model.QueryFlagged), with(model.QueryText, "a")), not(is(model.QueryRead))), ""},
		{and(is(model.QueryRead), with(model.QueryTo, "")), "A search term is empty."},
	} {
		err := ValidateQuery(&c.query)
		if c.want == "" && err != nil || c.want != "" && (!apperr.Is(err, apperr.Invalid) || err.Error() != c.want) {
			t.Errorf("%+v: %v, want %q", c.query, err, c.want)
		}
	}
}
