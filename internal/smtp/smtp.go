// Package smtp sends mail through the account's submission server (RFC 5321
// and RFC 6409).
package smtp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
)

// ErrUnanswered marks the error of a Send that gave the server the whole
// message and did not get its answer: the message may have gone out, and
// sending it again may deliver it twice.
var ErrUnanswered = errors.New("the server did not answer for the message")

// unanswered is an error that ErrUnanswered marks.
type unanswered struct{ error }

func (e unanswered) Is(target error) bool { return target == ErrUnanswered }
func (e unanswered) Unwrap() error        { return e.error }

// Send sends an already built message to recipients. It goes to all of them
// or, when the server refuses one, to none. See ErrUnanswered.
func Send(ctx context.Context, account *model.AccountConfig, credentials oauth.Credentials, from string, recipients []string, raw []byte) error {
	if len(recipients) == 0 {
		return apperr.NewInvalid("Add at least one recipient.")
	}
	for _, a := range append([]string{from}, recipients...) {
		if err := checkAddress(a); err != nil {
			return err
		}
	}
	return signIn(ctx, account, credentials, func(c *client) error { return c.send(from, recipients, raw) })
}

// Test checks that the server accepts the connection and the credentials.
func Test(ctx context.Context, account *model.AccountConfig, credentials oauth.Credentials) error {
	return signIn(ctx, account, credentials, func(c *client) error {
		if _, err := c.command("NOOP"); err != nil {
			return apperr.NewServer("The outgoing server did not accept the connection.")
		}
		return nil
	})
}

// checkAddress lets no address through that could end the command it goes
// in.
func checkAddress(a string) error {
	if address.Validate(a) == nil && !strings.ContainsFunc(a, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return nil
	}
	detail := "Missing domain or user"
	if at := strings.LastIndexByte(a, '@'); at >= 0 {
		detail = "Invalid email domain"
		if address.Validate(a[:at]+"@example.com") != nil {
			detail = "Invalid email user"
		}
	}
	return apperr.NewInvalid("Invalid e-mail address.").WithDetail(detail)
}

// signIn runs use on a connection that is ready to send.
func signIn(ctx context.Context, account *model.AccountConfig, credentials oauth.Credentials, use func(*client) error) error {
	_, err := oauth.SignIn(ctx, credentials, func(ctx context.Context, secret oauth.Secret) (struct{}, error) {
		c, err := open(ctx, account, secret)
		if err == nil {
			err = use(c)
			c.close()
		}
		inDoubt := errors.Is(err, ErrUnanswered)
		if ctx.Err() != nil && err != nil {
			err = ctx.Err()
		}
		if err = appError(err, secret); inDoubt {
			err = unanswered{err}
		}
		return struct{}{}, err
	})
	return err
}

func open(ctx context.Context, account *model.AccountConfig, secret oauth.Secret) (*client, error) {
	ep := &account.SMTP
	conn, err := netx.ConnectTCP(ctx, ep.Host, ep.Port)
	if err != nil {
		return nil, err
	}
	if ep.Security == model.SecurityTLS {
		if conn, err = secure(ctx, conn, ep); err != nil {
			return nil, err
		}
	}
	c := newClient(ctx, conn)
	if err := c.start(ep, account, secret); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

// start gets the connection from the server's greeting to where it takes
// mail.
func (c *client) start(ep *model.Endpoint, account *model.AccountConfig, secret oauth.Secret) error {
	if err := c.greet(); err != nil {
		return err
	}
	if ep.Security == model.SecurityStartTLS {
		if err := c.startTLS(ep); err != nil {
			return err
		}
	}
	if !account.SMTPAuth {
		return nil
	}
	return c.auth(account.Username, secret)
}

// auth signs in with PLAIN or LOGIN, or with a token by XOAUTH2, which
// Gmail, Outlook and Dovecot's submission service all take.
func (c *client) auth(user string, secret oauth.Secret) error {
	encode := base64.StdEncoding.EncodeToString
	var answers []string // to the server's challenges
	var command string
	switch {
	case secret.Bearer:
		if !c.offers.mechanism("XOAUTH2") {
			return errNoMechanism
		}
		return c.authToken(encode(oauth.XOAuth2.InitialResponse(user, secret.Value, "", 0)))
	case c.offers.mechanism("PLAIN"):
		command = "AUTH PLAIN " + encode([]byte("\x00"+user+"\x00"+secret.Value))
	case c.offers.mechanism("LOGIN"):
		command, answers = "AUTH LOGIN", []string{encode([]byte(user)), encode([]byte(secret.Value))}
	default:
		return errNoMechanism
	}
	r, err := c.command(command)
	for _, answer := range answers {
		if err != nil || r.code != 334 {
			break
		}
		r, err = c.command(answer)
	}
	return signInError(r, err)
}

// authToken sends the token. A server that refuses it says why in a
// challenge, which takes an empty answer before the refusal itself (RFC
// 7628, section 3.2.3).
func (c *client) authToken(response string) error {
	r, err := c.command("AUTH XOAUTH2 " + response)
	if err != nil || r.code != 334 {
		return signInError(r, err)
	}
	reason, _ := base64.StdEncoding.DecodeString(strings.TrimSpace(r.text()))
	if _, err = c.command(""); err == nil {
		err = errChallenge
	}
	return oauth.Refused(outgoing, oauth.ParseSASLError(reason), err.Error())
}

const outgoing = "outgoing server"

// signInError tells the refusal of a sign-in from others.
func signInError(r reply, err error) error {
	if refused, ok := errors.AsType[*refusal](err); ok {
		refused.signIn = refused.code >= 500
	} else if err == nil && r.code/100 != 2 {
		return errChallenge
	}
	return err
}

// send is one mail transaction.
func (c *client) send(from string, recipients []string, raw []byte) error {
	command := "MAIL FROM:<" + from + ">"
	if !ascii(from) || slices.ContainsFunc(recipients, func(a string) bool { return !ascii(a) }) {
		if !c.offers.utf8 {
			return clientError("Envelope contains non-ascii chars but server does not support SMTPUTF8")
		}
		command += " SMTPUTF8"
	}
	if !ascii(raw) {
		if !c.offers.eightBit {
			return clientError("Message contains non-ascii chars but server does not support 8BITMIME")
		}
		command += " BODY=8BITMIME"
	}
	_, err := c.command(command)
	for _, to := range recipients {
		if err != nil {
			break
		}
		_, err = c.command("RCPT TO:<" + to + ">")
	}
	if err == nil {
		err = c.data(raw)
	}
	if refused, ok := errors.AsType[*refusal](err); ok {
		refused.addresses = append([]string{from}, recipients...)
	}
	return err
}

func ascii[T string | []byte](s T) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// clientError is something LowMail and the server cannot agree on.
type clientError string

func (e clientError) Error() string { return "internal client error: " + string(e) }

const (
	errNoMechanism clientError = "No compatible authentication mechanism was found"
	errChallenge   clientError = "This mechanism does not expect a challenge"
	errNoStartTLS  clientError = "STARTTLS is not supported on this server"
)

// refusal is a reply that says no.
type refusal struct {
	code int
	text string
	// signIn: the server refused to sign the user in, and nothing else.
	signIn bool
	// addresses are the message's, which servers repeat in their replies.
	addresses []string
}

func (e *refusal) Error() string {
	kind := "transient"
	if e.code >= 500 {
		kind = "permanent"
	}
	s := fmt.Sprintf("%s error (%d)", kind, e.code)
	if e.text != "" {
		s += ": " + e.text
	}
	return s
}

// aboutSignIn: the server wants a sign-in, or did not take the one it got.
// Servers have too many codes for it to go by those alone.
func (e *refusal) aboutSignIn() bool {
	text := netx.LowerASCII(e.Error())
	for _, a := range e.addresses {
		text = strings.ReplaceAll(text, netx.LowerASCII(a), "")
	}
	return e.signIn || strings.Contains(text, "auth") || strings.Contains(text, "535")
}

// appError is what the interface shows for err. A refused token gets its
// code, so it is refreshed and tried once more.
func appError(err error, secret oauth.Secret) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*apperr.Error](err); ok {
		return err
	}
	detail := err.Error()
	refused, isRefusal := errors.AsType[*refusal](err)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return apperr.From(err)
	case secret.Bearer && err == errNoMechanism:
		return apperr.New(apperr.Auth, "The outgoing server does not offer OAuth sign-in (XOAUTH2).").
			WithCode(oauth.CodeUnsupported).WithDetail(detail)
	case secret.Bearer && (err == errChallenge || isRefusal && refused.aboutSignIn()):
		return oauth.Refused(outgoing, nil, detail)
	case isRefusal && refused.aboutSignIn():
		return apperr.New(apperr.Auth, "The outgoing server rejected the sign-in.").WithDetail(detail)
	case isRefusal:
		return apperr.NewServer("The outgoing server refused the message.").WithDetail(detail)
	case err == errNoStartTLS:
		return apperr.New(apperr.TLS, "Secure connection to the outgoing server failed.").WithDetail(detail)
	}
	return apperr.New(apperr.Network, "Could not reach the outgoing server.").WithDetail(detail)
}
