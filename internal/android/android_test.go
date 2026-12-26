package android

import (
	"testing"
	"time"
	_ "time/tzdata" // Windows has no database of its own
)

func TestLocation(t *testing.T) {
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name   string
		offset int // what Java says now, in winter
		want   int // in July
	}{
		{"Europe/Lisbon", 0, 3600}, // by name, so summer time is known
		{"America/Sao_Paulo", -3 * 3600, -3 * 3600},
		{"UTC", 0, 0},
		{"GMT+03:00", 3 * 3600, 3 * 3600}, // Java's own kind of name
		{"", -3600, -3600},
		{"Local", 7200, 7200}, // means UTC on Android
	} {
		if _, got := at.In(location(c.name, c.offset)).Zone(); got != c.want {
			t.Errorf("%q: %d seconds from UTC, want %d", c.name, got, c.want)
		}
	}
}
