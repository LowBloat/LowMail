package imap

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// serve listens on a port of its own and hands each connection to the next
// of the handlers.
func serve(t *testing.T, handlers ...func(net.Conn)) model.AccountConfig {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, handle := range handlers {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			handle(conn)
			conn.Close()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-done
	})
	return model.AccountConfig{Username: "alice@lowmail.test", IMAP: model.Endpoint{
		Host: "127.0.0.1", Port: uint16(listener.Addr().(*net.TCPAddr).Port), Security: model.SecurityNone,
	}}
}

func transcript(t *testing.T, text string) func(net.Conn) {
	return func(conn net.Conn) { follow(t, conn, text) }
}

func TestOpenWithPassword(t *testing.T) {
	account := serve(t, transcript(t, `
		S: * OK [CAPABILITY IMAP4rev1 LITERAL+ LOGINDISABLED] Ready
		C: A0001 LOGIN "alice@lowmail.test" "a \"b\" \\ ç"
		S: * CAPABILITY IMAP4rev1
		S: A0001 OK [CAPABILITY IMAP4rev1 IDLE] Logged in
		C: A0002 CAPABILITY
		S: * CAPABILITY IMAP4rev1 IDLE Auth=plain ID
		S: A0002 OK
		C: A0003 ID ("name" "LowMail" "version" "0")
		S: * ID NIL
		S: A0003 BAD no
		C: A0004 LOGOUT
		S: * BYE
		S: A0004 OK
	`))
	c, err := Open(t.Context(), account, oauth.WithPassword(`a "b" \ ç`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.Caps().List(), " "); got != "AUTH=PLAIN ID IDLE IMAP4REV1" {
		t.Error(got)
	}
	c.Logout()
}

// The context of the sign-in is not that of the connection.
func TestOpenOutlivesItsContext(t *testing.T) {
	account := serve(t, transcript(t, `
		S: * OK Ready
		C: A0001 LOGIN "alice@lowmail.test" "x"
		S: A0001 OK
		C: A0002 CAPABILITY
		S: A0002 OK
		C: A0003 NOOP
		S: A0003 OK
	`))
	ctx, cancel := context.WithCancel(t.Context())
	c, err := Open(ctx, account, oauth.WithPassword("x"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cancel()
	if err := c.Noop(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestOpenErrors(t *testing.T) {
	cases := []struct {
		name, password, transcript string
		kind                       apperr.Kind
		message, detail            string
	}{
		{"wrong password", "x", `
			S: * OK Ready
			C: A0001 LOGIN "alice@lowmail.test" "x"
			S: A0001 NO [AUTHENTICATIONFAILED] Authentication failed.
		`, apperr.Auth, "Wrong user name or password.", "[AUTHENTICATIONFAILED] Authentication failed."},
		{"a password no command can carry", "x\ny", `
			S: * OK Ready
		`, apperr.Auth, "Wrong user name or password.", `invalid character in input: '\n'`},
		{"dropped instead of an answer", "x", `
			S: * OK Ready
			C: A0001 LOGIN "alice@lowmail.test" "x"
			close
		`, apperr.Network, "The server closed the connection.", ""},
		{"too many connections", "x", `
			S: * BYE [LIMIT] Too many connections
		`, apperr.Network, "The IMAP server closed the connection.", "[LIMIT] Too many connections"},
		{"no greeting", "x", "close", apperr.Network, "The IMAP server closed the connection.", ""},
		{"another protocol", "x", `
			S: 220 smtp.x.org ESMTP
		`, apperr.Network, "Unexpected answer from the server.", "malformed greeting response"},
		{"dropped after the sign-in", "x", `
			S: * OK Ready
			C: A0001 LOGIN "alice@lowmail.test" "x"
			S: A0001 OK
			C: A0002 CAPABILITY
			S: * CAPABILITY IMAP4rev1
			close
		`, apperr.Network, "The server closed the connection.", ""},
		{"LOGIN is off", "x", `
			S: * OK [CAPABILITY IMAP4rev1 LOGINDISABLED AUTH=PLAIN] Ready
			C: A0001 AUTHENTICATE PLAIN
			S: +
			C: AGFsaWNlQGxvd21haWwudGVzdAB4
			S: A0001 NO nope
		`, apperr.Auth, "Wrong user name or password.", "nope"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			conn, err := Open(t.Context(), serve(t, transcript(t, c.transcript)), oauth.WithPassword(c.password))
			if conn != nil {
				t.Error("a connection")
			}
			wantError(t, err, c.kind, c.message, c.detail)
		})
	}
}

func encode(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestOpenWithToken(t *testing.T) {
	account := serve(t, transcript(t, `
		S: * OK Ready
		C: A0001 CAPABILITY
		S: * CAPABILITY IMAP4rev1 AUTH=PLAIN AUTH=XOAUTH2
		S: A0001 OK
		C: A0002 AUTHENTICATE XOAUTH2
		S: +
		C: `+encode("user=alice@lowmail.test\x01auth=Bearer token\x01\x01")+`
		S: A0002 OK Welcome
		C: A0003 CAPABILITY
		S: * CAPABILITY IMAP4rev1 IDLE
		S: A0003 OK
	`))
	tokens := oauth.NewTokenSource(oauth.Provider{}, "", &oauth.Grant{AccessToken: "token", ExpiresIn: time.Hour}, nil)
	c, err := Open(t.Context(), account, oauth.WithTokens(tokens))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if !c.Caps().Has("IDLE") || c.Caps().Has("AUTH=PLAIN") {
		t.Error(c.Caps().List())
	}
}

// The attempt alone: oauth.SignIn, which asks for another token, has its own
// tests.
func TestTokenRefused(t *testing.T) {
	const scope = `{"status":"insufficient_scope","scope":"mail"}`
	c := newConn(play(t, `
		C: A0001 CAPABILITY
		S: * CAPABILITY IMAP4rev1 AUTH=XOAUTH2 AUTH=OAUTHBEARER
		S: A0001 OK
		C: A0002 AUTHENTICATE OAUTHBEARER
		S: + 
		C: `+encode("n,a=alice@lowmail.test,\x01host=mail.x.org\x01port=993\x01auth=Bearer token\x01\x01")+`
		S: + `+encode(scope)+`
		C: AQ==
		S: A0002 NO Bad token
		C: A0003 CAPABILITY
		S: * CAPABILITY IMAP4rev1 AUTH=XOAUTH2
		S: A0003 OK
		C: A0004 AUTHENTICATE XOAUTH2
		S: + 
		C: `+encode("user=alice@lowmail.test\x01auth=Bearer token\x01\x01")+`
		S: + not base64!
		C: 
		S: A0004 NO [AUTHENTICATIONFAILED] Invalid credentials (Failure)
		C: A0005 CAPABILITY
		S: * CAPABILITY IMAP4rev1 AUTH=PLAIN
		S: A0005 OK
		C: A0006 CAPABILITY
		S: A0006 NO go away
		C: A0007 CAPABILITY
		S: * CAPABILITY IMAP4rev1 AUTH=XOAUTH2
		S: A0007 OK
		C: A0008 AUTHENTICATE XOAUTH2
		close
	`))
	account := model.AccountConfig{Username: "alice@lowmail.test", IMAP: model.Endpoint{Host: "mail.x.org", Port: 993}}
	for _, want := range []error{
		oauth.Refused("mail server", oauth.ParseSASLError([]byte(scope)), "Bad token"),
		oauth.Refused("mail server", nil, "[AUTHENTICATIONFAILED] Invalid credentials (Failure)"),
		apperr.New(apperr.Auth, "The mail server does not offer OAuth sign-in (XOAUTH2 or OAUTHBEARER).").WithCode(oauth.CodeUnsupported),
		apperr.NewServer("The server refused CAPABILITY."),
		apperr.New(apperr.Network, "The server closed the connection."),
	} {
		if err := c.signInWithToken(t.Context(), account, "token"); *apperr.From(err) != *apperr.From(want) {
			t.Errorf("%#v, want %#v", err, want)
		}
	}
}

// certificate is a self-signed one for localhost.
func certificate(t *testing.T) *tls.Config {
	t.Helper()
	key := must(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der := must(x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key))
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

const signedIn = `
	C: A0001 LOGIN "alice@lowmail.test" "alice"
	S: A0001 OK
	C: A0002 CAPABILITY
	S: * CAPABILITY IMAP4rev1
	S: A0002 OK
	C: A0003 UID FETCH 1 (UID FLAGS BODY.PEEK[])
	S: * 1 FETCH (UID 1 BODY[] "secret")
	S: A0003 OK
`

func TestTLS(t *testing.T) {
	config := certificate(t)
	implicit := func(conn net.Conn) { follow(t, tls.Server(conn, config), "S: * OK Ready"+signedIn) }
	startTLS := func(conn net.Conn) {
		in := bufio.NewReader(conn)
		io.WriteString(conn, "* OK [CAPABILITY IMAP4rev1 STARTTLS LOGINDISABLED] Ready\r\n")
		if line, _ := in.ReadString('\n'); line != "A0001 STARTTLS\r\n" {
			t.Errorf("client sent %q", line)
		}
		// Somebody in the middle adds answers in clear.
		io.WriteString(conn, "A0001 OK Begin TLS\r\nA0001 OK Welcome\r\n* CAPABILITY EVIL\r\nA0002 OK\r\n")
		follow(t, tls.Server(conn, config), signedIn)
	}
	for _, c := range []struct {
		name     string
		security model.Security
		serve    func(net.Conn)
	}{{"TLS", model.SecurityTLS, implicit}, {"STARTTLS", model.SecurityStartTLS, startTLS}} {
		t.Run(c.name, func(t *testing.T) {
			account := serve(t, c.serve)
			account.IMAP.Host, account.IMAP.Security, account.IMAP.AcceptInvalidCerts = "localhost", c.security, true
			conn, err := Open(t.Context(), account, oauth.WithPassword("alice"))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if got := conn.Caps().List(); len(got) != 1 {
				t.Error(got)
			}
			if raw, _, err := conn.FetchRaw(t.Context(), 1); err != nil || string(raw) != "secret" {
				t.Errorf("%q, %v", raw, err)
			}
		})
	}
	t.Run("not trusted", func(t *testing.T) {
		account := serve(t, func(conn net.Conn) { _ = tls.Server(conn, config).Handshake() })
		account.IMAP.Host, account.IMAP.Security = "localhost", model.SecurityTLS
		if _, err := Open(t.Context(), account, oauth.WithPassword("alice")); !apperr.Is(err, apperr.TLS) {
			t.Error(err)
		}
	})
	t.Run("no STARTTLS", func(t *testing.T) {
		account := serve(t, transcript(t, "S: * OK Ready\nC: A0001 STARTTLS\nS: A0001 BAD Unknown command"))
		account.IMAP.Security = model.SecurityStartTLS
		_, err := Open(t.Context(), account, oauth.WithPassword("alice"))
		wantError(t, err, apperr.TLS, "The IMAP server does not support STARTTLS.", "Unknown command")
	})
}

func TestGreetingTimeout(t *testing.T) {
	client, _ := pipe(t)
	c := newConn(client)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
	defer cancel()
	wantError(t, c.greet(ctx), apperr.Network, "The IMAP server did not greet in time.", "")
	client, _ = pipe(t)
	c = newConn(client)
	ctx, cancel = context.WithCancel(t.Context())
	time.AfterFunc(5*time.Millisecond, cancel)
	wantError(t, c.greet(ctx), apperr.Network, "Connection to the server failed.", "context canceled")
}
