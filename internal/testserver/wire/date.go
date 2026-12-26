package wire

import (
	"cmp"
	"strconv"
	"strings"
	"time"
)

var months = [...]string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

// Date is a day of the calendar, in whatever time zone its source has: IMAP
// searches compare dates without regard to the zone.
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// NewDate is false for a day that does not exist.
func NewDate(year int, month time.Month, day int) (Date, bool) {
	d := Date{year, month, day}
	return d, d == DateOf(time.Date(year, month, day, 0, 0, 0, 0, time.UTC))
}

// DateOf is the day of t in its own time zone.
func DateOf(t time.Time) Date {
	year, month, day := t.Date()
	return Date{year, month, day}
}

// Compare is negative when d is before other, 0 when they are the same day.
func (d Date) Compare(other Date) int {
	return cmp.Or(cmp.Compare(d.Year, other.Year), cmp.Compare(d.Month, other.Month), cmp.Compare(d.Day, other.Day))
}

// ParseDate reads a day as SEARCH has it, "7-Oct-2025".
func ParseDate(text string) (Date, bool) {
	parts := strings.Split(strings.TrimSpace(text), "-")
	if len(parts) != 3 {
		return Date{}, false
	}
	day, dayErr := strconv.ParseUint(strings.TrimPrefix(strings.TrimSpace(parts[0]), "+"), 10, 8)
	year, yearErr := strconv.ParseInt(parts[2], 10, 32)
	if dayErr != nil || yearErr != nil {
		return Date{}, false
	}
	for i, name := range months {
		if EqualFold(name, parts[1]) {
			return NewDate(int(year), time.Month(i+1), int(day))
		}
	}
	return Date{}, false
}

// ParseDateTime reads the date-time of APPEND, "7-Oct-2025 10:20:30 -0300".
func ParseDateTime(text string) (time.Time, bool) {
	fields := strings.Fields(text)
	if len(fields) != 3 {
		return time.Time{}, false
	}
	date, ok := ParseDate(fields[0])
	if !ok {
		return time.Time{}, false
	}
	clock := strings.Split(fields[1], ":")
	if len(clock) != 3 {
		return time.Time{}, false
	}
	hour, hourOK := clockNumber(clock[0], 23)
	minute, minuteOK := clockNumber(clock[1], 59)
	second, secondOK := clockNumber(clock[2], 60)
	zone, zoneOK := parseZone(fields[2])
	if !hourOK || !minuteOK || !secondOK || !zoneOK {
		return time.Time{}, false
	}
	return time.Date(date.Year, date.Month, date.Day, hour, minute, second, 0, zone), true
}

func clockNumber(s string, highest int) (int, bool) {
	if len(s) > 2 || !isDigits([]byte(s)) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n <= highest
}

func parseZone(s string) (*time.Location, bool) {
	if len(s) != 5 || s[0] != '+' && s[0] != '-' || !isDigits([]byte(s[1:])) {
		return nil, false
	}
	n, _ := strconv.Atoi(s[1:])
	offset := n/100*3600 + n%100*60
	if s[0] == '-' {
		offset = -offset
	}
	return time.FixedZone("", offset), offset > -86400 && offset < 86400
}
