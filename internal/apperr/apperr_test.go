package apperr

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"testing"
)

func TestJSON(t *testing.T) {
	for want, e := range map[string]*Error{
		`{"kind":"notFound","message":"Not found."}`:                       NewNotFound("Not found."),
		`{"kind":"auth","message":"x","detail":"d","code":"oauthRevoked"}`: New(Auth, "x").WithDetail("d").WithCode("oauthRevoked"),
		`{"kind":"sessionExpired","message":"The account was closed."}`:    New(SessionExpired, "The account was closed."),
	} {
		b, err := json.Marshal(e)
		if err != nil || string(b) != want {
			t.Errorf("got %s (%v), want %s", b, err, want)
		}
	}
}

func TestFrom(t *testing.T) {
	inner := New(TLS, "bad certificate")
	if got := From(fmt.Errorf("dial: %w", inner)); got != inner {
		t.Errorf("wrapped error not found: %v", got)
	}
	if From(nil) != nil || KindOf(nil) != "" {
		t.Error("nil is not an error")
	}
	for _, c := range []struct {
		err  error
		kind Kind
	}{
		{io.ErrUnexpectedEOF, Network},
		{fs.ErrNotExist, NotFound},
		{errors.New("boom"), Internal},
	} {
		if KindOf(c.err) != c.kind {
			t.Errorf("%v: got %s, want %s", c.err, KindOf(c.err), c.kind)
		}
	}
	if !IsConnection(io.EOF) || IsConnection(NewInvalid("x")) {
		t.Error("connection errors")
	}
}
