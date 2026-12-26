package mailparse

import (
	"bytes"
	"strings"
)

// DateTime is a date and time as a header field gives it, unchecked: a
// broken program may have written a 31st of February or 25 hours.
type DateTime struct {
	Year, Month, Day, Hour, Minute, Second int
	// Offset is the time zone in minutes east of UTC.
	Offset int
}

// UnixMilli is the time in milliseconds since the epoch. A day or an hour
// that does not exist counts on from the last one that does.
func (d DateTime) UnixMilli() int64 {
	// Years that start in March have the leap day at their end.
	year, month := d.Year+4800, d.Month-3
	if month < 0 {
		year, month = year-1, month+12
	}
	days := year*365 + year/4 - year/100 + year/400 + (month*62719+769)/2048 + d.Day - 1 - 2472632
	seconds := int64(days)*86400 + int64(d.Hour*3600+d.Minute*60+d.Second-d.Offset*60)
	return seconds * 1000
}

// Valid says whether every number is in its range. The length of the month
// is not checked.
func (d DateTime) Valid() bool {
	return d.Year >= 1900 && d.Year <= 3000 && d.Month >= 1 && d.Month <= 12 && d.Day >= 1 && d.Day <= 31 &&
		d.Hour <= 23 && d.Minute <= 59 && d.Second <= 59
}

// The fields of a date in the order they are written.
const (
	dateDay = iota
	dateMonth
	dateYear
	dateHour
	dateMinute
	dateSecond
	dateZone
	dateFields
)

// dateScanner reads "Mon, 2 Mar 2026 10:00:00 -0300" and what programs make
// of it: missing or long day names, long or numeric months, two-digit years,
// missing seconds, names of time zones, comments.
type dateScanner struct {
	field int
	// values are filled from the left: "+03" is worth 0300 until a space
	// after it says that it is a whole number.
	values [dateFields]int
	// digits are how many more each field may have; the ones over are
	// ignored.
	digits [dateFields]int
	// month has the first letters of the name of the month.
	month   [3]byte
	letters int
	west    bool
	// started is set by the first digit: only words come before it. open is
	// set while a field is being read.
	started, open bool
}

func newDateScanner() dateScanner {
	return dateScanner{digits: [dateFields]int{2, 2, 4, 2, 2, 2, 4}}
}

// ParseDate reads a date and time, false when there is none.
func ParseDate(value []byte) (DateTime, bool) {
	value = value[:fieldEnd(value, 0)]
	s := newDateScanner()
	cutOff := false
scan:
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case isLetter(c):
			s.open = true
			switch s.field {
			case dateMonth:
				if s.letters < len(s.month) {
					s.month[s.letters] = c | 0x20
				}
				s.letters++
			case dateZone:
				s.setZoneName(value[i:min(i+3, len(value))])
				i += 2
			default:
				for i+1 < len(value) && isLetter(value[i+1]) {
					i++
				}
			}
		case isDigit(c):
			if s.field == dateMonth && s.letters >= len(s.month) {
				// "Dec2026": the year follows the name without a space.
				s.endField()
			}
			s.addDigit(int(c - '0'))
		case c == ' ' || c == '\t':
			s.endOpen()
		case c == ':':
			if s.field == dateHour || s.field == dateMinute {
				s.endOpen()
			}
		case c == '\n':
			if i+1 == len(value) {
				break scan
			}
			i++
			s.endOpen()
		case c == '(':
			s.open = false
			if i = commentEnd(value, i+1); i < 0 {
				cutOff = true
				break scan
			}
		case c == '+':
			s.field = dateZone
		case c == '-':
			s.west = true
			s.field = dateZone
		case c == ';':
			// The date of a Received field is after a semicolon.
			s = newDateScanner()
		}
	}
	if s.field == dateZone && s.digits[dateZone] == 3 && !cutOff && endsWithSignAndDigit(value) {
		// "+3" is three hours, not thirty.
		s.values[dateZone] /= 10
	}
	return s.dateTime()
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isBlank(c byte) bool { return c == ' ' || c == '\t' }

func (s *dateScanner) addDigit(digit int) {
	s.open = true
	if s.field < dateFields && s.digits[s.field] > 0 {
		s.digits[s.field]--
		s.values[s.field] += digit * pow10(s.digits[s.field])
		s.started = true
	}
}

// endOpen ends the field that is being read, if there is one.
func (s *dateScanner) endOpen() {
	if s.open && s.started {
		s.endField()
	}
}

func (s *dateScanner) endField() {
	if s.field < dateFields {
		s.values[s.field] /= pow10(s.digits[s.field])
	}
	s.field++
	s.open = false
}

func pow10(n int) int { return [...]int{1, 10, 100, 1000, 10_000}[n] }

// setZoneName reads the zone names of RFC 822. All others are UTC, as RFC
// 5322 section 4.3 wants.
func (s *dateScanner) setZoneName(name []byte) {
	hours := 0
	switch string(name) {
	case "EDT":
		hours = 4
	case "EST", "CDT":
		hours = 5
	case "CST", "MDT":
		hours = 6
	case "MST", "PDT":
		hours = 7
	case "PST":
		hours = 8
	}
	s.west = hours > 0
	s.values[dateZone] = 100 * hours
	s.digits[dateZone] = 0
	s.endField()
}

func (s *dateScanner) dateTime() (DateTime, bool) {
	month := s.values[dateMonth]
	if s.letters >= len(s.month) {
		month = monthNumber(string(s.month[:]))
	}
	if s.field < dateZone || month < 1 || month > 12 {
		return DateTime{}, false
	}
	year := s.values[dateYear]
	switch {
	case year < 50:
		year += 2000
	case year < 100:
		year += 1900
	}
	zone := s.values[dateZone]
	offset := zone/100%24*60 + zone%100%60
	if s.west {
		offset = -offset
	}
	return DateTime{
		Year: year, Month: month, Day: s.values[dateDay],
		Hour: s.values[dateHour], Minute: s.values[dateMinute], Second: s.values[dateSecond],
		Offset: offset,
	}, true
}

func monthNumber(name string) int {
	i := strings.Index("jan feb mar apr may jun jul aug sep oct nov dec", name)
	if i < 0 {
		return 0
	}
	return i/4 + 1
}

func endsWithSignAndDigit(value []byte) bool {
	value = bytes.TrimRight(value, "\r\n")
	n := len(value)
	return n >= 2 && isDigit(value[n-1]) && (value[n-2] == '+' || value[n-2] == '-')
}

// commentEnd is the index of the parenthesis that closes a comment, -1 when
// the field ends before it.
func commentEnd(value []byte, from int) int {
	depth := 1
	for i := from; i < len(value); i++ {
		switch value[i] {
		case ')':
			if depth--; depth == 0 {
				return i
			}
		case '(':
			depth++
		case '\\':
			if i+1 < len(value) && value[i+1] == ')' {
				i++
			}
		case '\n':
			if i+1 == len(value) {
				return -1
			}
			i++
		}
	}
	return -1
}
