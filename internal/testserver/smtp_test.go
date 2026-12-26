package testserver_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/testserver"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// smtpClient talks to the SMTP server.
type smtpClient struct{ *rawClient }

func connectSMTP(t *testing.T, server *testserver.Server) smtpClient {
	t.Helper()
	c := smtpClient{connect(t, server.SMTPAddr())}
	if greeting := c.line(); !strings.HasPrefix(greeting, "220 ") {
		t.Fatalf("greeting %q", greeting)
	}
	return c
}

// reply reads a reply, which can have more than one line.
func (c smtpClient) reply() string {
	c.t.Helper()
	var lines []string
	for {
		line := c.line()
		lines = append(lines, line)
		if len(line) < 4 || line[3] != '-' {
			return strings.Join(lines, "\n")
		}
	}
}

// command sends a line and checks how the reply starts.
func (c smtpClient) command(line, want string) string {
	c.t.Helper()
	c.send(line + "\r\n")
	reply := c.reply()
	if !strings.HasPrefix(reply, want) {
		c.t.Errorf("%s: %q, want %s", line, reply, want)
	}
	return reply
}

func TestSubmissionAndLocalDelivery(t *testing.T) {
	server := start(t)
	c := connectSMTP(t, server)
	capabilities := strings.Split(c.command("EHLO client.example", "250-"), "\n")
	for _, line := range capabilities {
		if !strings.HasPrefix(line, "250") {
			t.Errorf("EHLO: %q", line)
		}
	}
	want := []string{"AUTH PLAIN LOGIN XOAUTH2 OAUTHBEARER", "SIZE 52428800", "8BITMIME", "SMTPUTF8", "ENHANCEDSTATUSCODES"}
	for i, line := range capabilities {
		capabilities[i] = line[4:]
	}
	if !slices.Equal(capabilities[1:], want) {
		t.Errorf("EHLO: %q", capabilities)
	}

	c.command("MAIL FROM:<alice@lowmail.test>", "530")
	c.command("VRFY bob", "252")
	c.command("AUTH PLAIN "+plainAuth(alice, "nope"), "535")
	c.command("AUTH PLAIN "+plainAuth(alice, "alice"), "235")
	c.command("RCPT TO:<bob@lowmail.test>", "503")
	c.command("MAIL FROM:<alice@lowmail.test> SIZE=1000 BODY=8BITMIME", "250")
	c.command("RCPT TO:<bob@lowmail.test>", "250")
	c.command("RCPT TO:<Alice@LowMail.test>", "250")
	c.command("RCPT TO:<someone@example.com>", "250")
	c.command("DATA", "354")
	c.send("From: Alice <alice@lowmail.test>\r\nTo: Bob <bob@lowmail.test>, someone@example.com\r\nSubject: SMTP test\r\n\r\n" +
		"First line\r\n..hidden dot line\r\n.\r\n")
	if reply := c.reply(); !strings.HasPrefix(reply, "250 2.0.0") {
		t.Errorf("the message: %q", reply)
	}
	c.command("RSET", "250")
	c.command("NOOP", "250")
	c.command("DATA", "503")
	c.command("BOGUS", "500")
	c.command("QUIT", "221")
	if !c.closed() {
		t.Error("QUIT closes the connection")
	}

	// Recipients elsewhere are recorded, and the dots are unstuffed.
	outbound := server.Outbound()
	if len(outbound) != 1 || outbound[0].From != alice || !slices.Equal(outbound[0].Rcpt, []string{"someone@example.com"}) {
		t.Fatalf("outbound %+v", outbound)
	}
	if raw := string(outbound[0].Raw); !strings.HasSuffix(raw, "First line\r\n.hidden dot line\r\n") {
		t.Errorf("raw %q", raw)
	}

	// Those with an account have it in the inbox, the one who is not in the
	// header too.
	for user, search := range map[string]string{
		bob:   `SUBJECT "SMTP test"`,
		alice: `SUBJECT "SMTP test" HEADER Return-Path alice`,
	} {
		imap := connect(t, server.IMAPAddr())
		imap.line()
		name, _, _ := strings.Cut(user, "@")
		imap.send("a LOGIN " + user + " " + name + "\r\nb SELECT INBOX\r\nc SEARCH " + search + "\r\n")
		imap.until("a OK")
		if selected := imap.until("b OK"); user == bob && !slices.Contains(selected, "* 4 EXISTS") {
			t.Errorf("SELECT: %q", selected)
		}
		if hits := strings.Fields(imap.until("c OK")[0]); len(hits) != 3 {
			t.Errorf("%s: SEARCH %q", user, hits)
		}
	}
}

func TestSMTPAuthentication(t *testing.T) {
	server := start(t, withoutSeed)
	b64 := func(s string) string { return wire.EncodeBase64([]byte(s)) }

	c := connectSMTP(t, server)
	c.command("HELO client", "250 ")
	if reply := c.command("AUTH LOGIN", "334"); reply != "334 VXNlcm5hbWU6" {
		t.Errorf("got %q", reply)
	}
	if reply := c.command(b64(bob), "334"); reply != "334 UGFzc3dvcmQ6" {
		t.Errorf("got %q", reply)
	}
	c.command(b64("bob"), "235")
	c.command("AUTH PLAIN x", "503")

	c = connectSMTP(t, server)
	c.command("EHLO client", "250")
	if reply := c.command("AUTH PLAIN", "334"); reply != "334 " {
		t.Errorf("got %q", reply)
	}
	c.command(plainAuth(alice, "alice"), "235")
	c.command("MAIL FROM:<>", "250")
	c.command("MAIL FROM:<x@y>", "503")
	server.DropConnections()
	if !c.closed() {
		t.Error("the connection is open")
	}
}
