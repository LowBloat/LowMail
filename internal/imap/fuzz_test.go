package imap

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// FuzzResponse feeds the reader and the parser what no server should send.
// Nothing may panic or take long, and how the data is cut into packets makes
// no difference.
func FuzzResponse(f *testing.F) {
	for _, c := range parseTests {
		f.Add([]byte(c.in + "\r\n"))
	}
	f.Add([]byte("* 1 FETCH (BODY[] {3}\r\na\r\n UID 5)\r\nA0001 OK done\r\n+ go\r\n"))
	f.Add([]byte("* 1 FETCH (BODY[] ~{3+}\r\nabc UID 5)\n* 1 FETCH (BODY[] {9999999999999999999999}\r\n)\r\n"))
	f.Add([]byte("* SEARCH 1 2\r\n* ESEARCH UID ALL 1:4294967295,4294967295\r\n* VANISHED (EARLIER) 4294967295:1\r\n"))
	f.Add([]byte("* X " + strings.Repeat("(", 200) + strings.Repeat(")", 199) + "\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		start := time.Now()
		var frames [][]byte
		r := newReader(bytes.NewReader(in))
		for {
			frame, err := r.next()
			if err != nil {
				break
			}
			frames = append(frames, bytes.Clone(frame))
			response, err := parseResponse(frame)
			if err != nil && response != nil {
				t.Errorf("%q: %#v and %v", frame, response, err)
			}
			inspect(response)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%d bytes took %s", len(in), took)
		}
		r = newReader(iotest.OneByteReader(bytes.NewReader(in)))
		for i, want := range frames {
			if got, err := r.next(); err != nil || !bytes.Equal(got, want) {
				t.Fatalf("response %d, byte by byte: %q, %v, want %q", i, got, err, want)
			}
		}
		if got, err := r.next(); err == nil {
			t.Fatalf("one response more, byte by byte: %q", got)
		}
	})
}

// inspect goes on with a response as the commands do.
func inspect(r response) {
	switch r := r.(type) {
	case *statusData:
		r.code.uids(chunkSize)
		r.code.number()
		r.code.words()
	case *fetchData:
		flagsOf(r.flags)
	case vanishedData:
		expand(r.uids, chunkSize)
	case listData:
		// ListFolders drops folders without a name.
		if r.path == "" {
			return
		}
		buildTree([]listData{r}, "", r.delimiter, nil, nil)
	}
}

// FuzzSession plays a whole session with a server that says anything.
func FuzzSession(f *testing.F) {
	f.Add([]byte("* LIST () \"/\" a\r\nA0001 OK\r\n* LSUB () \"/\" a\r\nA0002 OK\r\n* OK [UIDVALIDITY 1] x\r\n* 5 EXISTS\r\nA0003 OK\r\n" +
		"* SEARCH 1 2 3\r\nA0004 OK\r\n* 1 FETCH (UID 1 FLAGS (\\Seen))\r\nA0005 OK\r\n* THREAD (1 2)\r\nA0006 OK\r\n"))
	f.Add([]byte("A0001 OK\r\nA0002 OK\r\nA0003 OK [CLOSED]\r\n* VANISHED 1:3\r\nA0004 OK\r\nA0005 NO\r\nA0006 BAD\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		client, server := pipe(t)
		go io.Copy(io.Discard, server)
		go func() {
			server.Write(in)
			server.Close()
		}()
		c := newConn(client)
		c.caps = newCaps([]string{"QUOTA"})
		// A closed net.Pipe stays in memory until its deadline, and the
		// fuzzer opens thousands a second.
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		c.ListFolders(ctx, false)
		c.Select(ctx, "INBOX")
		c.AllUIDs(ctx)
		c.FetchSummaries(ctx, "INBOX", []uint32{1, 2, 3})
		c.ThreadReferences(ctx)
		c.Quota(ctx)
		c.Close()
	})
}
