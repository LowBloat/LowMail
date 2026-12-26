// Package apperr is the one error type of the whole engine. It crosses the
// RPC boundary as {kind, message, detail?, code?}; the interface translates
// kind and shows detail to people who want to know more.
package apperr

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"syscall"
)

// Kind says what went wrong, for the interface to translate.
type Kind string

const (
	// Auth: wrong user name or password.
	Auth Kind = "auth"
	// Network: the server cannot be reached or dropped the connection.
	Network Kind = "network"
	// TLS handshake or certificate problem.
	TLS      Kind = "tls"
	NotFound Kind = "notFound"
	// Invalid input from the caller.
	Invalid Kind = "invalid"
	// Server: it answered NO or BAD.
	Server Kind = "server"
	// Unsupported: the server lacks a capability the operation needs.
	Unsupported Kind = "unsupported"
	TooLarge    Kind = "tooLarge"
	// SessionExpired: the web session ended; the user must sign in again.
	SessionExpired Kind = "sessionExpired"
	Internal       Kind = "internal"
)

// Error is an error the interface can show. Treat one as immutable:
// WithDetail and WithCode return copies.
type Error struct {
	Kind    Kind   `json:"kind"`
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
	// Code is a finer reason than Kind that the interface has its own text
	// for (oauthRevoked, oauthScope...; see package oauth).
	Code string `json:"code,omitempty"`
}

func (e *Error) Error() string { return e.Message }

// New makes an error of a kind.
func New(kind Kind, message string) *Error { return &Error{Kind: kind, Message: message} }

// NewInvalid is New(Invalid, message).
func NewInvalid(message string) *Error { return New(Invalid, message) }

// NewNotFound is New(NotFound, message).
func NewNotFound(message string) *Error { return New(NotFound, message) }

// NewInternal is New(Internal, message).
func NewInternal(message string) *Error { return New(Internal, message) }

// NewServer is New(Server, message).
func NewServer(message string) *Error { return New(Server, message) }

// NewUnsupported is New(Unsupported, message).
func NewUnsupported(message string) *Error { return New(Unsupported, message) }

// WithDetail returns a copy with the detail set.
func (e *Error) WithDetail(detail string) *Error {
	c := *e
	c.Detail = detail
	return &c
}

// WithCode returns a copy with the code set.
func (e *Error) WithCode(code string) *Error {
	c := *e
	c.Code = code
	return &c
}

// IsConnection reports errors after which the connection that produced them
// must be dropped.
func (e *Error) IsConnection() bool { return e.Kind == Network || e.Kind == TLS }

// From turns any error into an *Error: itself when it already is one (or
// wraps one), otherwise by what it is (network, missing file, time out).
// From(nil) is nil.
func From(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if errors.Is(err, fs.ErrNotExist) {
		return NewNotFound("Not found.").WithDetail(err.Error())
	}
	message := "Connection to the server failed."
	var netErr net.Error
	switch {
	case errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaConnRefused):
		message = "The server refused the connection."
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.As(err, &netErr) && netErr.Timeout():
		message = "The server did not answer in time."
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, net.ErrClosed),
		errors.Is(err, context.Canceled), errors.As(err, &netErr):
	default:
		var op *net.OpError
		if !errors.As(err, &op) {
			return NewInternal("Something went wrong.").WithDetail(err.Error())
		}
	}
	return New(Network, message).WithDetail(err.Error())
}

// wsaConnRefused is WSAECONNREFUSED, which Windows sockets return instead
// of ECONNREFUSED.
const wsaConnRefused = syscall.Errno(10061)

// KindOf is the kind of an error; "" for nil.
func KindOf(err error) Kind {
	if e := From(err); e != nil {
		return e.Kind
	}
	return ""
}

// Is reports whether err is of the given kind.
func Is(err error, kind Kind) bool { return err != nil && KindOf(err) == kind }

// IsConnection reports errors after which a connection must be dropped.
func IsConnection(err error) bool {
	e := From(err)
	return e != nil && e.IsConnection()
}

// InvalidData is the error for data that does not decode.
func InvalidData(err error) *Error { return NewInvalid("Invalid data.").WithDetail(err.Error()) }
