package oauth

import (
	"context"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
)

const (
	// maxHead is the longest request head read from the browser.
	maxHead = 8 << 10
	// readTimeout is how long one connection may take to send its request.
	readTimeout = 10 * time.Second
)

// Loopback is the desktop's redirect target (RFC 8252, section 7.3): a
// listener on 127.0.0.1 at a random port that waits for the browser to come
// back from the provider with the authorization code.
//
// Only GET /callback with the state of the sign-in in progress counts;
// anything else (another program poking the port, a stale tab, a favicon
// request) gets a short answer and the wait goes on, so it can neither
// finish nor cancel the sign-in. The page the browser shows carries no token
// or code.
type Loopback struct {
	listener net.Listener
}

// Pages are the texts the browser tab shows once it is back.
type Pages struct {
	Done   string
	Failed string
}

// DefaultPages are the texts in English.
func DefaultPages() Pages {
	return Pages{
		Done:   "You are signed in. Close this tab and return to LowMail.",
		Failed: "The sign-in did not finish. Return to LowMail and try again.",
	}
}

// NewLoopback listens on 127.0.0.1 at a port the system picks, until Wait
// returns or Close.
func NewLoopback() (*Loopback, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, apperr.NewInternal("Could not wait for the browser to come back.").WithDetail(err.Error())
	}
	return &Loopback{listener}, nil
}

// RedirectURI is the address for the authorization request.
func (l *Loopback) RedirectURI() string { return fmt.Sprintf("http://%s/callback", l.listener.Addr()) }

// Close stops listening. Wait does it too.
func (l *Loopback) Close() error { return l.listener.Close() }

type outcome struct {
	code string
	err  error
}

// Wait waits up to limit for the browser to bring back the code of request.
// Call it once.
func (l *Loopback) Wait(ctx context.Context, request *AuthRequest, limit time.Duration, pages Pages) (string, error) {
	outcomes := make(chan outcome, 1)
	server := &http.Server{
		ReadTimeout:    readTimeout,
		WriteTimeout:   readTimeout,
		MaxHeaderBytes: maxHead,
		ErrorLog:       log.New(io.Discard, "", 0),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if o := answer(w, r, request, pages); o != nil {
				select {
				case outcomes <- *o:
				default: // The browser asked twice; the first counts.
				}
			}
		}),
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		server.Serve(l.listener)
	}()
	defer func() {
		server.Close()
		<-served
	}()
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	select {
	case o := <-outcomes:
		return o.code, o.err
	case <-timeout.C:
		return "", apperr.New(apperr.Auth, "The sign-in was not finished in the browser in time.").WithCode(CodeState)
	case <-ctx.Done():
		return "", apperr.From(ctx.Err())
	}
}

// answer handles one request; nil when it is not the answer of this sign-in.
func answer(w http.ResponseWriter, r *http.Request, request *AuthRequest, pages Pages) *outcome {
	path, query, _ := strings.Cut(r.RequestURI, "?")
	if r.Method != http.MethodGet || path != "/callback" {
		respond(w, http.StatusNotFound, "")
		return nil
	}
	params := formDecode(query)
	if request.CheckState(params["state"]) != nil {
		respond(w, http.StatusBadRequest, pages.Failed)
		return nil
	}
	if code, refused := params["error"]; refused {
		respond(w, http.StatusOK, pages.Failed)
		return &outcome{err: AuthorizationError(code, params["error_description"])}
	}
	if params["code"] == "" {
		respond(w, http.StatusBadRequest, pages.Failed)
		return nil
	}
	respond(w, http.StatusOK, pages.Done)
	return &outcome{code: params["code"]}
}

// formDecode reads a query; the last of the same name counts, and bad
// escapes stay as they are.
func formDecode(query string) map[string]string {
	unescape := func(s string) string { return netx.PercentDecode(strings.ReplaceAll(s, "+", " ")) }
	out := map[string]string{}
	for pair := range strings.SplitSeq(query, "&") {
		if pair != "" {
			name, value, _ := strings.Cut(pair, "=")
			out[unescape(name)] = unescape(value)
		}
	}
	return out
}

// respond sends the whole page before it returns: the server closes right
// after the answer that counts.
func respond(w http.ResponseWriter, status int, text string) {
	body := `<!doctype html><html><head><meta charset="utf-8"><title>LowMail</title></head>` +
		`<body style="font-family:sans-serif;margin:3rem"><p>` + html.EscapeString(text) + `</p></body></html>`
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Connection", "close")
	w.WriteHeader(status)
	io.WriteString(w, body)
	http.NewResponseController(w).Flush()
}
