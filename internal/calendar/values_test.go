package calendar

import (
	"slices"
	"testing"
	"time"
)

func at(s string) time.Time {
	t, err := time.Parse("2006-01-02T15:04:05", s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestDateValues(t *testing.T) {
	for _, c := range []struct {
		text string
		kind DateKind
		want string
	}{
		{"20261224", KindDate, "2026-12-24T00:00:00"},
		{" 20261224,20261225", KindDate, "2026-12-24T00:00:00"},
		{"20260228T235959", KindLocal, "2026-02-28T23:59:59"},
		{"20261201T130000Z", KindUTC, "2026-12-01T13:00:00"},
		{"20261201T1300z", KindUTC, "2026-12-01T13:00:00"},
		{"20240229T0900", KindLocal, "2024-02-29T09:00:00"},
		{"16010101T000000", KindLocal, "1601-01-01T00:00:00"},
		// Digits left out or padded.
		{"2026121T090000", KindLocal, "2026-12-01T09:00:00"},
		{"20261201T 9 5 0", KindLocal, "2026-12-01T09:05:00"},
		// A leap second.
		{"20161231T235960Z", KindUTC, "2017-01-01T00:00:00"},
	} {
		if got, ok := ParseDateValue(c.text); !ok || got != (DateValue{c.kind, at(c.want)}) {
			t.Errorf("%q: %v, %v", c.text, got, ok)
		}
	}
	for _, bad := range []string{
		"", ",", "Z", "2026", "20260229", "20261301", "20260132", "20260001", "2026-12-01", "20261201090000", "20261201t090000",
		"20261201T", "20261201T09", "20261201T240000", "20261201T096000", "20261201T090061", "20261201T0900000", "20261201T090000X",
		"99999999999999999999", "+9999999 1 1T000000", "- 2026 1 1T000000", "20261201T090000/PT1H", "２０２６１２０１",
	} {
		if v, ok := ParseDateValue(bad); ok {
			t.Errorf("%q was read as %v", bad, v)
		}
	}
	p := Property{Name: "EXDATE", Params: []Param{{"VALUE", "date"}}, Value: "20261201T090000Z,x,20261202, ,20261203"}
	want := []DateValue{{KindDate, at("2026-12-01T00:00:00")}, {KindDate, at("2026-12-02T00:00:00")}, {KindDate, at("2026-12-03T00:00:00")}}
	if got := p.Dates(); !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
}

func TestDurations(t *testing.T) {
	for text, want := range map[string]int64{
		"P1W": 7 * 86_400, "-PT15M": -900, "+P1DT2H": 86_400 + 7_200, "PT1H30M15S": 5415, "p2w3d": 17 * 86_400, " PT0S ": 0,
		"P0000000000000000000000001D": 86_400,
		// 8000 years, for events that never end.
		"P2920000D": 2_920_000 * 86_400,
	} {
		if got, ok := ParseDuration(text); !ok || got != want {
			t.Errorf("%q: %d, %v", text, got, ok)
		}
	}
	for _, bad := range []string{
		"", "P", "PT", "P1H", "PT1D", "P1", "PT1H3", "1D", "PTM", "P1X", "P-1D", "PT1.5H", "P1é", "--P1D",
		"P99999999999999W", "P9223372036854775807D", "PT99999999999999999999999S",
	} {
		if got, ok := ParseDuration(bad); ok {
			t.Errorf("%q was read as %d", bad, got)
		}
	}
	day := DateValue{KindDate, at("2026-12-31T00:00:00")}
	for seconds, want := range map[int64]string{0: "2027-01-01", 3600: "2027-01-01", 86_400 * 2: "2027-01-02", -86_400: "2027-01-01"} {
		if got := day.Add(seconds).local(); got != want {
			t.Errorf("a day and %d seconds: %s", seconds, got)
		}
	}
	noon := DateValue{KindUTC, at("2026-12-31T12:00:00")}
	if got := noon.Add(-86_400).Add(1); got != (DateValue{KindUTC, at("2026-12-30T12:00:01")}) {
		t.Error(got)
	}
	// The end of time.
	for range 3 {
		noon = noon.Add(maxDuration)
	}
	if got := noon.local(); got != "+262142-12-31T00:00:00" {
		t.Error(got)
	}
}

func TestOffsets(t *testing.T) {
	for text, want := range map[string]int64{"+0530": 19_800, "-033015": -(3*3600 + 30*60 + 15), " +0000 ": 0, "-0000": 0} {
		if got, ok := parseOffset(text); !ok || got != want {
			t.Errorf("%q: %d, %v", text, got, ok)
		}
	}
	for _, bad := range []string{"", "0530", "+530", "+05:30", "+05300", "+05é0", "Z"} {
		if got, ok := parseOffset(bad); ok {
			t.Errorf("%q was read as %d", bad, got)
		}
	}
}

func TestRuleParts(t *testing.T) {
	rule := ParseRule("freq=weekly; ByDay = MO, ,we,;X;COUNT=1;COUNT=2")
	if v, ok := rule.Get("FREQ"); !ok || v != "weekly" {
		t.Error(rule)
	}
	if v, _ := rule.Get("COUNT"); v != "1" {
		t.Error("the first one counts:", v)
	}
	if got := rule.List("BYDAY"); !slices.Equal(got, []string{"MO", "we"}) || rule.List("BYMONTH") != nil {
		t.Error(got)
	}
	for code, want := range map[string]ByDay{
		"SU": {0, time.Sunday}, "2su": {2, time.Sunday}, "-1FR": {-1, time.Friday}, " +3TH ": {3, time.Thursday}, "0MO": {0, time.Monday},
	} {
		if got, ok := ParseByDay(code); !ok || got != want {
			t.Errorf("%q: %v, %v", code, got, ok)
		}
	}
	for _, bad := range []string{"", "S", "XX", "1", "+", "x1MO", "1é", "€", "99999999999MO", "1.5MO"} {
		if got, ok := ParseByDay(bad); ok {
			t.Errorf("%q was read as %v", bad, got)
		}
	}
}

func TestNthWeekday(t *testing.T) {
	for _, c := range []struct {
		year    int
		month   time.Month
		n       int
		weekday time.Weekday
		want    int
	}{
		{2026, 2, -1, time.Saturday, 28}, {2026, 2, 1, time.Sunday, 1}, {2026, 2, 4, time.Saturday, 28}, {2026, 2, 5, time.Monday, 0},
		{2026, 2, -5, time.Monday, 0}, {2026, 8, 5, time.Monday, 31}, {2026, 8, -5, time.Monday, 3}, {2026, 12, -1, time.Thursday, 31},
		{2024, 2, 5, time.Thursday, 29}, {2026, 3, 0, time.Monday, 0}, {2026, 1, 53, time.Monday, 0},
		{2026, 3, 1 << 30, time.Monday, 0}, {2026, 3, -1 << 30, time.Monday, 0},
		{2026, 0, 1, time.Monday, 0}, {2026, 13, 1, time.Monday, 0},
	} {
		got, ok := NthWeekday(c.year, c.month, c.n, c.weekday)
		if ok != (c.want != 0) || ok && got != time.Date(c.year, c.month, c.want, 0, 0, 0, 0, time.UTC) {
			t.Errorf("%+v: %v, %v", c, got, ok)
		}
	}
}
