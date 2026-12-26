package oauth

import (
	"context"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

func startLoopback(t *testing.T) (*Loopback, *AuthRequest) {
	t.Helper()
	l, err := NewLoopback()
	if err != nil {
		t.Fatal(err)
	}
	if uri := l.RedirectURI(); !strings.HasPrefix(uri, "http://127.0.0.1:") || !strings.HasSuffix(uri, "/callback") {
		t.Fatal(uri)
	}
	request, err := NewAuthRequest(generic(), l.RedirectURI(), "")
	if err != nil {
		t.Fatal(err)
	}
	return l, request
}

// get sends one request on a connection of its own and returns the answer.
func get(t *testing.T, uri, line string) string {
	t.Helper()
	u, _ := url.Parse(uri)
	c, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, line+" HTTP/1.1\r\nHost: 127.0.0.1\r\n\r\n")
	b, err := io.ReadAll(c)
	if err != nil {
		t.Error(line, err)
	}
	return string(b)
}

type waited struct {
	code string
	err  error
}

func wait(t *testing.T, l *Loopback, request *AuthRequest) <-chan waited {
	done := make(chan waited, 1)
	go func() {
		code, err := l.Wait(t.Context(), request, 10*time.Second, DefaultPages())
		done <- waited{code, err}
	}()
	return done
}

func TestOnlyTheMatchingStateFinishes(t *testing.T) {
	l, request := startLoopback(t)
	uri := l.RedirectURI()
	done := wait(t, l, request)
	// A connection a browser opens in advance holds nothing up.
	u, _ := url.Parse(uri)
	idle, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	for line, status := range map[string]string{
		"GET /favicon.ico": "404",
		"POST /callback?code=x&state=" + request.State:         "404",
		"GET /callback/?code=x&state=" + request.State:         "404",
		"GET /callback?code=evil&state=forged":                 "400",
		"GET /callback?code=evil":                              "400",
		"GET /callback":                                        "400",
		"GET /callback?error=access_denied&state=forged":       "400", // no cancel without the state
		"GET /callback?code=&state=" + request.State:           "400",
		"GET /callback?state=" + request.State + "&state=last": "400",
	} {
		if page := get(t, uri, line); !strings.HasPrefix(page, "HTTP/1.1 "+status) {
			t.Errorf("%s: %.40s", line, page)
		}
	}
	page := get(t, uri, "GET /callback?code=the%2Dcode+%26&state="+request.State)
	if !strings.HasPrefix(page, "HTTP/1.1 200") || !strings.Contains(page, "signed in") || !strings.HasSuffix(page, "</html>") {
		t.Error(page)
	}
	for _, header := range []string{
		"Content-Type: text/html; charset=utf-8", "Cache-Control: no-store", "Referrer-Policy: no-referrer", "Connection: close",
		"Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'",
	} {
		if !strings.Contains(page, "\r\n"+header+"\r\n") {
			t.Errorf("no %s in\n%s", header, page)
		}
	}
	if strings.Contains(page, "the-code") || strings.Contains(page, request.State) {
		t.Error("the page repeats the code")
	}
	if got := <-done; got.code != "the-code &" || got.err != nil {
		t.Errorf("%+v", got)
	}
	if c, err := net.Dial("tcp", u.Host); err == nil {
		c.Close()
		t.Error("still listening")
	}
}

func TestRefusalAndTimeout(t *testing.T) {
	l, request := startLoopback(t)
	done := wait(t, l, request)
	page := get(t, l.RedirectURI(), "GET /callback?error=access_denied&error_description=No%21+100%+way&state="+request.State)
	if !strings.HasPrefix(page, "HTTP/1.1 200") || !strings.Contains(page, "did not finish") {
		t.Error(page)
	}
	if e := wantCode(t, (<-done).err, apperr.Auth, CodeDenied); e.Detail != "access_denied: No! 100% way" {
		t.Error(e.Detail)
	}

	l, request = startLoopback(t)
	_, err := l.Wait(t.Context(), request, 20*time.Millisecond, DefaultPages())
	if e := wantCode(t, err, apperr.Auth, CodeState); e.Message != "The sign-in was not finished in the browser in time." {
		t.Error(e.Message)
	}

	l, request = startLoopback(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.Wait(ctx, request, time.Hour, DefaultPages()); err == nil {
		t.Error("cancelled")
	}
	l, _ = startLoopback(t)
	if err := l.Close(); err != nil {
		t.Error(err)
	}
}

func TestPagesAreEscaped(t *testing.T) {
	l, request := startLoopback(t)
	go l.Wait(t.Context(), request, time.Second, Pages{Done: "<b>&", Failed: "x"})
	if page := get(t, l.RedirectURI(), "GET /callback?code=c&state="+request.State); !strings.Contains(page, "<p>&lt;b&gt;&amp;</p>") {
		t.Error(page)
	}
}
