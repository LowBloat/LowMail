package imap

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// Open connects and signs in: with a password, or with an OAuth access token
// (once more with a new one when the first is refused). ctx bounds the
// sign-in, not the connection.
func Open(ctx context.Context, account model.AccountConfig, credentials oauth.Credentials) (*Conn, error) {
	return oauth.SignIn(ctx, credentials, func(ctx context.Context, secret oauth.Secret) (*Conn, error) {
		c, err := connect(ctx, account.IMAP)
		if err != nil {
			return nil, err
		}
		if err := c.signIn(ctx, account, secret); err != nil {
			c.Close()
			return nil, err
		}
		return c, nil
	})
}

// connect reaches the server, over TLS if the account says so, up to where
// it waits for the sign-in.
func connect(ctx context.Context, server model.Endpoint) (*Conn, error) {
	sock, err := netx.ConnectTCP(ctx, server.Host, server.Port)
	if err != nil {
		return nil, err
	}
	if server.Security == model.SecurityTLS {
		if sock, err = netx.Upgrade(ctx, sock, server.Host, server.AcceptInvalidCerts); err != nil {
			return nil, err
		}
	}
	c := newConn(sock)
	if err := c.greet(ctx); err != nil {
		c.Close()
		return nil, err
	}
	if server.Security != model.SecurityStartTLS {
		return c, nil
	}
	done, err := c.exec(ctx, "STARTTLS", nil)
	if err == nil && done.word != "ok" {
		err = refused(done)
	}
	if err != nil {
		c.Close()
		e := apperr.From(err)
		detail := e.Detail
		if detail == "" {
			detail = e.Message
		}
		return nil, apperr.New(apperr.TLS, "The IMAP server does not support STARTTLS.").WithDetail(detail)
	}
	if sock, err = netx.Upgrade(ctx, sock, server.Host, server.AcceptInvalidCerts); err != nil {
		return nil, err
	}
	// A new Conn: whatever came in clear, beyond the answer to STARTTLS
	// too, may have been put there by somebody in the middle.
	return newConn(sock), nil
}

// greet waits for the server's greeting.
func (c *Conn) greet(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, netx.ConnectTimeout)
	defer cancel()
	defer c.limit(ctx)()
	r, err := c.receive()
	greeting, ok := r.(*statusData)
	switch {
	case err != nil:
	case !ok || greeting.tag != "*":
		// Not an IMAP server: it must not see a password.
		err = syntaxError("greeting")
	case greeting.word == "bye":
		err = io.EOF
	case greeting.code.name == "CAPABILITY":
		c.caps = newCaps(strings.Fields(upperASCII(greeting.code.args)))
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, io.EOF):
		return apperr.New(apperr.Network, "The IMAP server closed the connection.").WithDetail(c.bye)
	case errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(ctx.Err(), context.Canceled):
		return apperr.New(apperr.Network, "The IMAP server did not greet in time.")
	}
	return c.fail(ctx, err)
}

// signIn authenticates, and then learns what the server can do: many tell
// more of it once they know who asks.
func (c *Conn) signIn(ctx context.Context, account model.AccountConfig, secret oauth.Secret) error {
	var err error
	if secret.Bearer {
		err = c.signInWithToken(ctx, account, secret.Value)
	} else {
		err = c.signInWithPassword(ctx, account.Username, secret.Value)
	}
	if err != nil {
		return err
	}
	if _, err := c.capabilities(ctx); err != nil {
		return err
	}
	if !c.caps.Has("ID") {
		return nil
	}
	// Some servers (and their logs) like to know the client.
	name, version, _ := strings.Cut(netx.UserAgent, "/")
	return ignoreRefusal(c.run(ctx, fmt.Sprintf("ID (%s %s %s %s)", Quote("name"), Quote(name), Quote("version"), Quote(version)), nil))
}

// capabilities asks the server for its capabilities and returns how the
// command ended.
func (c *Conn) capabilities(ctx context.Context) (*statusData, error) {
	var names []string
	done, err := c.exec(ctx, "CAPABILITY", func(r response) {
		if some, ok := r.(capabilityData); ok {
			names = append(names, some...)
		}
	})
	if err != nil {
		return nil, err
	}
	c.caps = newCaps(names)
	return done, nil
}

func (c *Conn) signInWithPassword(ctx context.Context, user, password string) error {
	var done *statusData
	var err error
	if c.caps.Has("LOGINDISABLED") && c.caps.Has("AUTH=PLAIN") {
		done, _, err = c.authenticate(ctx, "PLAIN", []byte("\x00"+user+"\x00"+password), nil)
	} else {
		done, err = c.exec(ctx, "LOGIN "+Quote(user)+" "+Quote(password), nil)
	}
	wrong := apperr.New(apperr.Auth, "Wrong user name or password.")
	switch {
	case apperr.Is(err, apperr.Invalid):
		// A character that no command can carry.
		return wrong.WithDetail(apperr.From(err).Detail)
	case err != nil:
		return err
	case done.word != "ok":
		return wrong.WithDetail(done.text)
	}
	return nil
}

// signInWithToken signs in with an OAuth access token: OAUTHBEARER when the
// server offers it, else XOAUTH2.
func (c *Conn) signInWithToken(ctx context.Context, account model.AccountConfig, token string) error {
	done, err := c.capabilities(ctx)
	if err != nil {
		return err
	}
	if done.word != "ok" {
		return apperr.NewServer("The server refused CAPABILITY.")
	}
	var offered []string
	for _, name := range c.caps.List() {
		if mechanism, ok := strings.CutPrefix(name, "AUTH="); ok {
			offered = append(offered, mechanism)
		}
	}
	mechanism, ok := oauth.PickMechanism(offered)
	if !ok {
		return apperr.New(apperr.Auth, "The mail server does not offer OAuth sign-in (XOAUTH2 or OAUTHBEARER).").
			WithCode(oauth.CodeUnsupported)
	}
	first := mechanism.InitialResponse(account.Username, token, account.IMAP.Host, account.IMAP.Port)
	done, challenge, err := c.authenticate(ctx, string(mechanism), first, mechanism.AfterError())
	if err != nil {
		return err
	}
	if done.word != "ok" {
		text := done.text
		if text == "" {
			text = "The server refused the operation."
		}
		return oauth.Refused("mail server", oauth.ParseSASLError(challenge), text)
	}
	return nil
}

// authenticate runs AUTHENTICATE with a mechanism that sends everything in
// its first message. A challenge after it is the server's error, which it
// sends before the final NO: it is answered with afterError and returned.
func (c *Conn) authenticate(ctx context.Context, mechanism string, first, afterError []byte) (done *statusData, challenge []byte, err error) {
	defer c.limit(ctx)()
	tag, err := c.send(ctx, "AUTHENTICATE "+mechanism)
	if err != nil {
		return nil, nil, err
	}
	answer := first
	for {
		r, err := c.next(ctx)
		if err != nil {
			return nil, nil, err
		}
		switch d := r.(type) {
		case *statusData:
			if d.tag == tag {
				return d, challenge, nil
			}
		case goAhead:
			if answer == nil {
				// What is not base64 is no error of the kind we read.
				challenge, _ = base64.StdEncoding.DecodeString(d.text)
				answer = afterError
			}
			line := base64.StdEncoding.EncodeToString(answer) + "\r\n"
			answer = nil
			if err := c.write(ctx, []byte(line)); err != nil {
				return nil, nil, err
			}
		}
	}
}
