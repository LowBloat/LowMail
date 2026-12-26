package imap

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// play runs a server that follows a transcript and returns the client's end
// of the connection. Lines with "S: " are sent and those with "C: " must
// come from the client; "close" ends the connection. After the last line
// the server stays silent, and nothing more may come.
func play(t *testing.T, transcript string) net.Conn {
	t.Helper()
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		follow(t, server, transcript)
	}()
	t.Cleanup(func() {
		client.Close()
		<-done
	})
	return client
}

func follow(t *testing.T, conn net.Conn, transcript string) {
	in := bufio.NewReader(conn)
	var out strings.Builder
	send := func() bool {
		if out.Len() == 0 {
			return true
		}
		_, err := io.WriteString(conn, out.String())
		out.Reset()
		return err == nil
	}
	for line := range strings.Lines(transcript) {
		line = strings.TrimSuffix(line, "\n")
		if text, ok := strings.CutPrefix(strings.TrimLeft(line, "\t"), "S: "); ok {
			out.WriteString(text + "\r\n")
			continue
		}
		if !send() {
			return
		}
		switch text, ok := strings.CutPrefix(strings.TrimLeft(line, "\t"), "C: "); {
		case ok:
			got, err := in.ReadString('\n')
			if err != nil {
				t.Errorf("waiting for %q: %v", text, err)
				return
			}
			if got != text+"\r\n" {
				t.Errorf("client sent\n%q, want\n%q", got, text+"\r\n")
				return
			}
		case strings.TrimSpace(line) == "close":
			return
		case strings.TrimSpace(line) != "":
			t.Errorf("transcript: %q", line)
			return
		}
	}
	if !send() {
		return
	}
	if extra, err := io.ReadAll(in); len(extra) > 0 {
		t.Errorf("client also sent %q (%v)", extra, err)
	}
}

// script is a signed-in connection to a server that follows a transcript,
// whose first command has the tag A0001.
func script(t *testing.T, caps, transcript string) *Conn {
	t.Helper()
	c := newConn(play(t, transcript))
	c.caps = newCaps(strings.Fields(caps))
	return c
}

// inbox makes INBOX the selected folder, with a number of messages.
func (c *Conn) inbox(exists uint32) *Conn {
	c.selected = &Selected{Path: "INBOX", UIDValidity: 7, Exists: exists, NewKeywords: true}
	return c
}

func wantError(t *testing.T, err error, kind apperr.Kind, message, detail string) {
	t.Helper()
	var e *apperr.Error
	if !errors.As(err, &e) || e.Kind != kind || e.Message != message || e.Detail != detail {
		t.Errorf("error %#v, want %s %q (%q)", err, kind, message, detail)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// pipe is a connection to a server the test plays itself.
func pipe(t *testing.T) (client, server net.Conn) {
	client, server = net.Pipe()
	t.Cleanup(func() {
		client.Close()
		server.Close()
	})
	return client, server
}

func readLine(t *testing.T, conn net.Conn, want string) {
	got := make([]byte, len(want))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != want {
		t.Errorf("client sent %q (%v), want %q", got, err, want)
	}
}
