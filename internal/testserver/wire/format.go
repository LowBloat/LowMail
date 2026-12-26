package wire

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// quotable says whether s can be sent as a quoted string.
func quotable[T ~string | ~[]byte](s T) bool {
	if len(s) >= 1024 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

// AppendLiteral appends "{n}", a line break and the data.
func AppendLiteral[T ~string | ~[]byte](out []byte, data T) []byte {
	out = fmt.Appendf(out, "{%d}\r\n", len(data))
	return append(out, data...)
}

// AppendString appends s as a quoted string when that is safe, else as a
// literal.
func AppendString[T ~string | ~[]byte](out []byte, s T) []byte {
	if !quotable(s) {
		return AppendLiteral(out, s)
	}
	out = append(out, '"')
	out = append(out, s...)
	return append(out, '"')
}

// AppendNString appends a string, or NIL when it is not there.
func AppendNString[T ~string | ~[]byte](out []byte, s T, ok bool) []byte {
	if !ok {
		return append(out, "NIL"...)
	}
	return AppendString(out, s)
}

// FormatString is s as AppendString writes it, for a mailbox name in a
// response.
func FormatString(s string) string { return string(AppendString(nil, s)) }

// FormatFlags is `(\Seen \Flagged)`, with \Recent at the end if the message
// is recent.
func FormatFlags(flags []string, recent bool) string {
	out := strings.Join(flags, " ")
	if recent {
		if out != "" {
			out += " "
		}
		out += `\Recent`
	}
	return "(" + out + ")"
}

// FormatDateTime is an IMAP date-time with its quotes:
// "07-Oct-2025 10:20:30 -0300".
func FormatDateTime(t time.Time) string { return t.Format(`"02-Jan-2006 15:04:05 -0700"`) }

// FormatUIDSet is a compact set, "1:3,5,9:10", in the order given.
func FormatUIDSet(uids []uint32) string {
	var out []byte
	for i := 0; i < len(uids); i++ {
		start, end := uids[i], uids[i]
		for i+1 < len(uids) && uids[i+1] == end+1 {
			end++
			i++
		}
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = strconv.AppendUint(out, uint64(start), 10)
		if end != start {
			out = append(out, ':')
			out = strconv.AppendUint(out, uint64(end), 10)
		}
	}
	return string(out)
}
