package imap

import (
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"
	"testing/iotest"
)

func TestReader(t *testing.T) {
	long := strings.Repeat("x", 100_000)
	cases := []struct {
		name, in string
		want     []string
	}{
		{"lines", "* OK hi\r\n* 3 EXISTS\r\nA0001 OK\r\n", []string{"* OK hi", "* 3 EXISTS", "A0001 OK"}},
		{"literal", "* 1 FETCH (BODY[] {5}\r\na\r\nb\n UID 7)\r\n* X\r\n", []string{"* 1 FETCH (BODY[] {5}\r\na\r\nb\n UID 7)", "* X"}},
		{"several literals", "* L ({1}\r\na{2}\r\nbc {0}\r\n)\r\n", []string{"* L ({1}\r\na{2}\r\nbc {0}\r\n)"}},
		{"literal that ends in a CR", "* L {2}\r\nx\r\n\r\n* Y\r\n", []string{"* L {2}\r\nx\r\n", "* Y"}},
		{"binary literal", "* L ~{2}\r\n\x00\r\r\n", []string{"* L ~{2}\r\n\x00\r"}},
		{"plus", "* L {2+}\r\nab\r\n", []string{"* L {2+}\r\nab"}},
		{"text that looks like a literal", "* OK use {5}\r\nA0001 NO not {9}\r\n+ {3}\r\n* X\r\n",
			[]string{"* OK use {5}", "A0001 NO not {9}", "+ {3}", "* X"}},
		{"no literals", "* LIST () \"/\" foo{5}\r\n* L {x}\r\n* L {}\r\n* L \"{5}\"\r\n* Y\r\n",
			[]string{`* LIST () "/" foo{5}`, "* L {x}", "* L {}", `* L "{5}"`, "* Y"}},
		{"line feed inside a line", "* L \"a\nb\"\r\n", []string{"* L \"a\nb\""}},
		{"empty line", "\r\n* X\r\n", []string{"", "* X"}},
		{"longer than the buffer", "* X " + long + "\r\n* L {100000}\r\n" + long + "\r\n", []string{"* X " + long, "* L {100000}\r\n" + long}},
	}
	for _, c := range cases {
		for name, src := range map[string]io.Reader{
			"whole": strings.NewReader(c.in), "byte by byte": iotest.OneByteReader(strings.NewReader(c.in)),
			"with EOF": iotest.DataErrReader(strings.NewReader(c.in)),
		} {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				r := newReader(src)
				for _, want := range c.want {
					if got, err := r.next(); err != nil || string(got) != want {
						t.Fatalf("%.80q, %v, want %.80q", got, err, want)
					}
				}
				if got, err := r.next(); err != io.EOF {
					t.Errorf("after the end: %q, %v", got, err)
				}
			})
		}
	}
}

// A read that times out in the middle of a response loses nothing.
func TestReaderGoesOnAfterATimeout(t *testing.T) {
	in := "* 1 FETCH (BODY[] {5}\r\na\r\nbc UID 7)\r\n"
	for cut := range len(in) {
		src := io.MultiReader(strings.NewReader(in[:cut]), iotest.ErrReader(os.ErrDeadlineExceeded))
		r := newReader(src)
		if _, err := r.next(); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		r.src.Reset(strings.NewReader(in[cut:]))
		if got, err := r.next(); err != nil || string(got) != in[:len(in)-2] {
			t.Fatalf("cut at %d: %q, %v", cut, got, err)
		}
	}
}

func TestReaderLimits(t *testing.T) {
	for _, in := range []string{
		"* L {536870913}\r\nabc",
		"* L {18446744073709551615}\r\nabc",
		"* L {4294967295}\r\nabc",
		"* L {536870900}\r\n",
	} {
		if _, err := newReader(strings.NewReader(in)).next(); err != errTooLarge && err != io.EOF {
			t.Errorf("%q: %v", in, err)
		}
	}
	endless := io.MultiReader(strings.NewReader("* SEARCH"), repeat(strings.Repeat(" 1", 4000)))
	if _, err := newReader(endless).next(); err != errTooLarge {
		t.Errorf("endless line: %v", err)
	}
	literals := io.MultiReader(strings.NewReader("* X {0}\r\n"), repeat(strings.Repeat("x", 8000)+" {0}\r\n"))
	if _, err := newReader(literals).next(); err != errTooLarge {
		t.Errorf("endless literals: %v", err)
	}
}

// Memory follows what arrives, not what the server announces.
func TestReaderDoesNotTrustTheAnnouncedSize(t *testing.T) {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := newReader(strings.NewReader("* L {500000000}\r\nabc")).next(); err != io.EOF {
		t.Error(err)
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > 4<<20 {
		t.Errorf("%d bytes for a literal that never came", used)
	}
}

type repeat string

func (r repeat) Read(p []byte) (int, error) { return copy(p, r), nil }
