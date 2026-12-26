package mailparse

import (
	"testing"
	"time"
)

func TestParseDate(t *testing.T) {
	for value, want := range map[string]string{
		"Mon, 2 Mar 2026 10:00:00 -0300":              "2026-03-02T10:00:00-03:00",
		" Mon, 02 Mar 2026 10:00:00 -0300\r\n":        "2026-03-02T10:00:00-03:00",
		"2 Mar 2026 10:00:00 +0530":                   "2026-03-02T10:00:00+05:30",
		"Mon,2 Mar 2026 10:00 +0000":                  "2026-03-02T10:00:00Z",
		"mon, 2 mar 2026 10:00:00 gmt":                "2026-03-02T10:00:00Z",
		"Monday, 2 March 2026 10:00:00 +0000":         "2026-03-02T10:00:00Z",
		"Mon,\r\n 2 Mar\r\n\t2026 10:00:00 -0300":     "2026-03-02T10:00:00-03:00",
		"Mon, 2 Mar 2026 10:00:00 -0300 (BRT)":        "2026-03-02T10:00:00-03:00",
		"Mon (a (b) c), 2 Mar 2026 10:00:00 +0000":    "2026-03-02T10:00:00Z",
		"from a by b; Mon, 2 Mar 2026 10:00:00 +0000": "2026-03-02T10:00:00Z",
		// Years of two digits and names of zones (RFC 5322 section 4.3).
		"21 Nov 97 09:55:06 GMT": "1997-11-21T09:55:06Z",
		"21 Nov 26 09:55:06 EST": "2026-11-21T09:55:06-05:00",
		"21 Nov 26 09:55:06 EDT": "2026-11-21T09:55:06-04:00",
		"21 Nov 26 09:55:06 PST": "2026-11-21T09:55:06-08:00",
		"21 Nov 26 09:55:06 BRT": "2026-11-21T09:55:06Z",
		// Programs that get the zone wrong.
		"2 Mar 2026 10:00:00 +3":   "2026-03-02T10:00:00+03:00",
		"2 Mar 2026 10:00:00 +03":  "2026-03-02T10:00:00+03:00",
		"2 03 2026 10:00:00 +0000": "2026-03-02T10:00:00Z",
		// A year written against the name of the month.
		"2 Mar2026 10:00:00 +0000":   "2026-03-02T10:00:00Z",
		"2 March2026 10:00:00 +0000": "2026-03-02T10:00:00Z",
		// What comes after the field does not count.
		"2 Mar 2026 10:00:00 +3\r\nSubject: (": "2026-03-02T10:00:00+03:00",
		"2 Mar 2026 10:00:00 +0300\nX: 1 -2":   "2026-03-02T10:00:00+03:00",
	} {
		date, ok := ParseDate([]byte(value))
		if !ok || !date.Valid() {
			t.Errorf("ParseDate(%q) = %+v, %v", value, date, ok)
			continue
		}
		at, err := time.Parse(time.RFC3339, want)
		if err != nil {
			t.Fatal(err)
		}
		if got := date.UnixMilli(); got != at.UnixMilli() {
			t.Errorf("ParseDate(%q) is %s, want %s", value, time.UnixMilli(got).UTC(), want)
		}
		_, offset := at.Zone()
		if date.Offset != offset/60 {
			t.Errorf("ParseDate(%q).Offset = %d, want %d", value, date.Offset, offset/60)
		}
	}
}

func TestParseDateRefuses(t *testing.T) {
	for _, value := range []string{
		"", " \r\n", "soon", "Mon, 2", "2 Fev 2026 10:00:00 +0000", "2 13 2026 10:00:00 +0000",
		"(2 Mar 2026 10:00:00 +0000", "2 Mar 2026\r\n10:00:00 +0000", "::::", "+-+-", "2026-03-02T10:00:00Z",
	} {
		if date, ok := ParseDate([]byte(value)); ok {
			t.Errorf("ParseDate(%q) = %+v", value, date)
		}
	}
}

func TestDateValid(t *testing.T) {
	for value, want := range map[string]bool{
		"31 Dec 2026 23:59:59 +0000": true,
		"32 Dec 2026 10:00:00 +0000": false,
		"1 Dec 2026 25:00:00 +0000":  false,
		"1 Dec 2026 10:60:00 +0000":  false,
		"1 Dec 0 10:00:00 +0000":     true, // Taken as the year 2000.
		"1 Dec 1500 10:00:00 +0000":  false,
	} {
		date, ok := ParseDate([]byte(value))
		if !ok || date.Valid() != want {
			t.Errorf("ParseDate(%q) = %+v, %v; want valid %v", value, date, ok, want)
		}
	}
}

func TestUnixMilli(t *testing.T) {
	for day := time.Date(1899, 12, 25, 1, 2, 3, 0, time.UTC); day.Year() < 2105; day = day.AddDate(0, 0, 13) {
		d := DateTime{Year: day.Year(), Month: int(day.Month()), Day: day.Day(), Hour: 1, Minute: 2, Second: 3}
		if d.UnixMilli() != day.UnixMilli() {
			t.Fatalf("%s: %d, want %d", day, d.UnixMilli(), day.UnixMilli())
		}
	}
	// A 31st of February counts on into March.
	d := DateTime{Year: 2026, Month: 2, Day: 31}
	if got, want := d.UnixMilli(), time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC).UnixMilli(); got != want {
		t.Errorf("got %d, want %d", got, want)
	}
}
