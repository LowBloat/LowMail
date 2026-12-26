package testserver_test

import (
	"bufio"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

const (
	alice = "alice@lowmail.test"
	bob   = "bob@lowmail.test"
	// patience is how long a test waits for an answer.
	patience = 10 * time.Second
)

// start runs a server with the demo data on free ports until the test ends.
func start(t *testing.T, change ...func(*testserver.Config)) *testserver.Server {
	t.Helper()
	config := testserver.DefaultConfig()
	config.IMAPPort, config.SMTPPort, config.SievePort = 0, 0, 0
	for _, f := range change {
		f(&config)
	}
	server, err := testserver.Start(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Shutdown)
	return server
}

// rawClient talks to a server line by line. Its methods end the test when the
// connection fails.
type rawClient struct {
	t      *testing.T
	conn   net.Conn
	reader *bufio.Reader
}

func connect(t *testing.T, addr netip.AddrPort) *rawClient {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr.String(), patience)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &rawClient{t: t, conn: conn, reader: bufio.NewReader(conn)}
}

func (c *rawClient) send(data string) {
	c.t.Helper()
	if _, err := io.WriteString(c.conn, data); err != nil {
		c.t.Fatal(err)
	}
}

// line is the next line without its line end.
func (c *rawClient) line() string {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(patience))
	line, err := c.reader.ReadString('\n')
	if err != nil {
		c.t.Fatalf("after %q: %v", line, err)
	}
	return strings.TrimRight(line, "\r\n")
}

// bytes reads exactly n bytes.
func (c *rawClient) bytes(n int) []byte {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(patience))
	out := make([]byte, n)
	if _, err := io.ReadFull(c.reader, out); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// until reads lines up to the first one with the prefix, which is the last of
// those it returns.
func (c *rawClient) until(prefix string) []string {
	c.t.Helper()
	var lines []string
	for {
		line := c.line()
		lines = append(lines, line)
		if strings.HasPrefix(line, prefix) {
			return lines
		}
	}
}

// closed says whether the server closes the connection without another word.
func (c *rawClient) closed() bool {
	_ = c.conn.SetReadDeadline(time.Now().Add(patience))
	_, err := c.reader.ReadByte()
	timeout, ok := err.(net.Error)
	return err != nil && !(ok && timeout.Timeout())
}

// plainAuth is the response of the mechanism PLAIN.
func plainAuth(user, password string) string {
	return wire.EncodeBase64([]byte("\x00" + user + "\x00" + password))
}

// sampleMessage is a short message to Alice.
func sampleMessage(subject string) string {
	return "From: Test <test@example.com>\r\nTo: Alice <alice@lowmail.test>\r\nSubject: " + subject +
		"\r\nDate: Tue, 7 Oct 2025 10:20:30 -0300\r\nMessage-ID: <" + strings.ReplaceAll(subject, " ", "-") +
		"@example.com>\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nHello from the integration tests.\r\n"
}
