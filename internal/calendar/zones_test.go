package calendar

import (
	"fmt"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/LowBloat/LowMail/internal/model"
)

// zoneText is a VCALENDAR with one VTIMEZONE. An observance is written as
// "DTSTART from to", and after that the lines it has besides them.
func zoneText(tzid string, observances ...string) string {
	var out strings.Builder
	out.WriteString("BEGIN:VCALENDAR\r\nBEGIN:VTIMEZONE\r\nTZID:" + tzid + "\r\n")
	for _, o := range observances {
		f := strings.SplitN(o, " ", 4)
		fmt.Fprintf(&out, "BEGIN:STANDARD\r\nDTSTART:%s\r\nTZOFFSETFROM:%s\r\nTZOFFSETTO:%s\r\n", f[0], f[1], f[2])
		if len(f) == 4 {
			out.WriteString(f[3] + "\r\n")
		}
		out.WriteString("END:STANDARD\r\n")
	}
	out.WriteString("END:VTIMEZONE\r\nEND:VCALENDAR\r\n")
	return out.String()
}

func firstZone(t *testing.T, text string) *zone {
	t.Helper()
	for _, z := range ZonesOf(Parse(text)[0]).byID {
		return z
	}
	t.Fatal("no zone")
	return nil
}

// check compares the instants of wall-clock times, both as they are written.
func (z *zone) check(t *testing.T, want map[string]string) {
	t.Helper()
	for local, utc := range want {
		if got := unix(z.toUTC(at(local).Unix())); got != at(utc) {
			t.Errorf("%s is %s, want %s", local, got.Format("2006-01-02T15:04:05"), utc)
		}
	}
}

func TestZoneRules(t *testing.T) {
	firstZone(t, google).check(t, map[string]string{
		"2026-01-15T07:00:00": "2026-01-15T12:00:00",
		"2026-07-15T08:00:00": "2026-07-15T12:00:00",
		// 2026: DST from 8 March 07:00 UTC to 1 November 06:00 UTC.
		"2026-03-08T01:59:59": "2026-03-08T06:59:59",
		"2026-03-08T03:00:00": "2026-03-08T07:00:00",
		"2026-11-01T00:59:59": "2026-11-01T04:59:59",
		"2026-11-01T02:00:00": "2026-11-01T07:00:00",
		// The first one of a repeated hour; a skipped one with the offset
		// before it.
		"2026-11-01T01:30:00": "2026-11-01T05:30:00",
		"2026-03-08T02:30:00": "2026-03-08T07:30:00",
	})
	// Last Sundays, as Outlook writes them.
	outlook := firstZone(t, zoneText("W. Europe Standard Time",
		"16010101T030000 +0200 +0100 RRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=-1SU;BYMONTH=10",
		"16010101T020000 +0100 +0200 RRULE:FREQ=YEARLY;INTERVAL=1;BYDAY=-1SU;BYMONTH=3"))
	outlook.check(t, map[string]string{
		"2026-03-29T01:59:00": "2026-03-29T00:59:00",
		"2026-03-29T03:00:00": "2026-03-29T01:00:00",
		"2026-10-25T03:00:00": "2026-10-25T02:00:00",
		"2026-06-01T09:00:00": "2026-06-01T07:00:00",
		// Before every onset: the offset the first one changes from.
		"1500-06-01T09:00:00": "1500-06-01T08:00:00",
	})
	// One offset all year.
	firstZone(t, zoneText("Brasilia", "19700101T000000 -0300 -0300")).check(t, map[string]string{
		"2026-06-01T09:00:00": "2026-06-01T12:00:00",
	})
	// The other ways to write a rule: any Sunday from the 8th on, a day of
	// the month, and the day of DTSTART.
	for _, rule := range []string{"BYDAY=SU;BYMONTHDAY=8,9,10,11,12,13,14;BYMONTH=3", "BYMONTH=3;BYMONTHDAY=8", ""} {
		firstZone(t, zoneText("X", "20200308T020000 -0500 -0400 RRULE:FREQ=YEARLY;"+rule, "20201101T020000 -0400 -0500 RRULE:FREQ=YEARLY")).
			check(t, map[string]string{"2026-03-08T01:00:00": "2026-03-08T06:00:00", "2026-03-08T04:00:00": "2026-03-08T08:00:00"})
	}
}

func TestZoneDates(t *testing.T) {
	// Zones written as one observance per change, without RRULE.
	firstZone(t, zoneText("Custom",
		"20260329T010000 +0000 +0100 RDATE:20270328T010000,20280326\r\nRDATE;VALUE=DATE:20290325\r\nRDATE:20000101T000000",
		"20261025T020000 +0100 +0000 RDATE:20271031T020000",
	)).check(t, map[string]string{
		"2000-02-01T00:00:00": "2000-02-01T00:00:00",
		"2026-01-01T00:00:00": "2026-01-01T00:00:00",
		"2026-07-01T01:00:00": "2026-07-01T00:00:00",
		"2026-12-01T00:00:00": "2026-12-01T00:00:00",
		"2027-04-01T01:00:00": "2027-04-01T00:00:00",
		"2028-01-01T00:00:00": "2028-01-01T00:00:00",
		"2029-01-01T01:00:00": "2029-01-01T00:00:00",
	})
}

func TestZoneRulesThatEnded(t *testing.T) {
	// Brazil had its last summer time in 2018. The changes of the years
	// around a time are not enough to know its offset.
	for _, ends := range [][2]string{
		{"UNTIL=20180218T020000Z", "UNTIL=20171015T030000Z"},
		{"UNTIL=20180217T240000", "UNTIL=20171015"},
		{"COUNT=10", "COUNT=10"},
	} {
		firstZone(t, zoneText("America/Sao_Paulo",
			"20090215T000000 -0200 -0300 RRULE:FREQ=YEARLY;BYMONTH=2;BYDAY=3SU;"+ends[0],
			"20190217T000000 -0200 -0300",
			"20081019T000000 -0300 -0200 RRULE:FREQ=YEARLY;BYMONTH=10;BYDAY=3SU;"+ends[1],
		)).check(t, map[string]string{
			"2017-12-01T10:00:00": "2017-12-01T12:00:00",
			"2018-06-01T10:00:00": "2018-06-01T13:00:00",
			"2026-12-01T10:00:00": "2026-12-01T13:00:00",
			"2060-01-01T10:00:00": "2060-01-01T13:00:00",
		})
	}
	firstZone(t, zoneText("X",
		"20000301T000000 -0200 -0300 RRULE:FREQ=YEARLY;UNTIL=20190301T020000Z",
		"20001001T000000 -0300 -0200 RRULE:FREQ=YEARLY;UNTIL=20181001T030000Z",
	)).check(t, map[string]string{"2018-12-01T10:00:00": "2018-12-01T12:00:00", "2026-12-01T10:00:00": "2026-12-01T13:00:00"})
}

// TestZonesOfTheWorld writes the changes of real zones as VTIMEZONEs and
// reads every half an hour around them.
func TestZonesOfTheWorld(t *testing.T) {
	for _, name := range []string{
		"America/New_York", "America/Sao_Paulo", "America/St_Johns", "Europe/Lisbon", "Europe/Moscow", "Africa/Casablanca",
		"Asia/Tehran", "Australia/Lord_Howe", "Pacific/Apia", "Pacific/Auckland", "Asia/Kolkata",
	} {
		location, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		offsetAt := func(utc int64) int64 {
			_, offset := time.Unix(utc, 0).In(location).Zone()
			return int64(offset)
		}
		written := func(offset int64) string {
			sign := '+'
			if offset < 0 {
				sign, offset = '-', -offset
			}
			return fmt.Sprintf("%c%02d%02d%02d", sign, offset/3600, offset/60%60, offset%60)
		}
		const day = 86_400
		begin := at("2005-01-01T00:00:00").Unix()
		observances := []string{"20050101T000000 " + written(offsetAt(begin)) + " " + written(offsetAt(begin))}
		changes := []int64{begin + 3*day}
		_, end := time.Unix(begin, 0).In(location).ZoneBounds()
		for !end.IsZero() && end.Year() < 2035 {
			utc := end.Unix()
			if from, to := offsetAt(utc-1), offsetAt(utc); from != to {
				observances = append(observances, unix(utc+from).Format("20060102T150405 ")+written(from)+" "+written(to))
				changes = append(changes, utc)
			}
			_, end = end.ZoneBounds()
		}
		if name == "America/New_York" && len(changes) != 61 {
			t.Fatalf("%d changes in New York", len(changes)-1)
		}
		z := firstZone(t, zoneText(name, observances...))
		for _, change := range changes {
			for local := change - 2*day; local < change+2*day; local += 1800 {
				before, after := offsetAt(local-day), offsetAt(local+day)
				want := local - before
				if first := local - max(before, after); offsetAt(first) == max(before, after) {
					want = first
				} else if last := local - min(before, after); offsetAt(last) == min(before, after) {
					want = last
				}
				if got := z.toUTC(local); got != want {
					t.Fatalf("%s: %s is %s, want %s", name, unix(local), unix(got), unix(want))
				}
			}
		}
	}
}

func TestZonesAreFoundByName(t *testing.T) {
	text := zoneText(" Custom Zone ", "19700101T000000 +0100 +0100") + zoneText("other", "19700101T000000 +0200 +0200")
	cal := Parse(text)[0]
	cal.Children = append(cal.Children, Parse(text)[1].Children...)
	zones := ZonesOf(cal)
	nine := DateValue{KindLocal, at("2026-06-01T09:00:00")}
	for tzid, want := range map[string]string{
		"Custom Zone": "2026-06-01T08:00:00", " custom ZONE": "2026-06-01T08:00:00", "OTHER": "2026-06-01T07:00:00",
		"gmt": "2026-06-01T09:00:00", "Etc/UTC": "2026-06-01T09:00:00", "Europe/Lisbon": "", "": "",
	} {
		got := zones.EventTime(nine, tzid)
		if got.Local != "2026-06-01T09:00:00" || got.AllDay || model.Str(got.TZ) != strings.TrimSpace(tzid) || (got.TZ == nil) != (tzid == "") {
			t.Errorf("%q: %+v", tzid, got)
		}
		if (got.UTC == nil) != (want == "") || got.UTC != nil && *got.UTC != at(want).UnixMilli() {
			t.Errorf("%q: %v, want %s", tzid, model.Str(got.TZ), want)
		}
	}
	// Dates have no zone, and what is in UTC is in no other.
	if got := zones.EventTime(DateValue{KindDate, at("2026-06-01T00:00:00")}, "other"); got != (model.EventTime{Local: "2026-06-01", AllDay: true}) {
		t.Errorf("%+v", got)
	}
	if got := zones.EventTime(DateValue{KindUTC, nine.Time}, "other"); *got.TZ != "UTC" || *got.UTC != nine.Time.UnixMilli() {
		t.Errorf("%+v", got)
	}
	// Parts that cannot be read are left out, and so are zones without any.
	broken := ZonesOf(Parse(zoneText("Broken", "2026 +0100 +0100", "19700101T000000 0100 +0100", "19700101T000000 +0100 x"))[0])
	if got := broken.EventTime(nine, "Broken"); got.UTC != nil {
		t.Errorf("%+v", got)
	}
}

func TestHostileZones(t *testing.T) {
	// As many observances as fit, all with their own offsets, rules and
	// dates: reading an invitation takes time for each of them a few times,
	// not once for every offset.
	var observances []string
	for i := range 3000 {
		rule := []string{
			"RRULE:FREQ=YEARLY;BYMONTH=2;BYMONTHDAY=31", "RRULE:FREQ=YEARLY;BYMONTH=99;BYDAY=2147483647SU", "RRULE:FREQ=YEARLY;BYDAY=5SU;BYMONTH=2",
			"RRULE:FREQ=YEARLY;UNTIL=99991231T000000Z;COUNT=2147483647", "RRULE:FREQ=YEARLY;BYMONTHDAY=0,4294967295",
		}[i%5]
		offset := fmt.Sprintf("%02d%02d%02d", i%99, i/60%60, i%60)
		observances = append(observances, "00010101T000000 -"+offset+" +"+offset+" "+rule)
	}
	z := firstZone(t, zoneText("X", observances...))
	for i := range int64(2000) {
		local := at("2026-01-01T00:00:00").Unix() + i*3600
		if utc := z.toUTC(local); utc < local-100*3600 || utc > local+100*3600 {
			t.Fatalf("%d is %d", local, utc)
		}
	}
	var dates strings.Builder
	dates.WriteString("RDATE:20260101T000000")
	for i := range int64(60_000) {
		dates.WriteString(unix(at("2026-01-01T00:00:00").Unix() + i).Format(",20060102T150405"))
	}
	z = firstZone(t, zoneText("X", "20200101T000000 +0000 +0100 "+dates.String()))
	for range 100 {
		z.check(t, map[string]string{"2026-06-01T09:00:00": "2026-06-01T08:00:00"})
	}
}
