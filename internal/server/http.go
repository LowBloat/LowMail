package server

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// A http.Server's own ReadTimeout and WriteTimeout are for a whole request:
// long enough for a big upload over a slow line, or for an event stream, they
// would protect nothing. Here a client may take as long as it needs while it
// keeps sending or taking data.
const (
	// stallTimeout is how long a client may take to send the next piece of a
	// request, or to take the next piece of an answer.
	stallTimeout = 60 * time.Second
	// strangerTimeout is for the whole request of someone who has not signed
	// in.
	strangerTimeout = 30 * time.Second
	// leftoverSize is how much is read of what is left of a request that is
	// answered before it was read whole.
	leftoverSize = 256 << 20
	// writeSize is the size of a piece of an answer.
	writeSize = 64 << 10
)

// answer is the ResponseWriter of every request: each piece written gets
// time of its own.
type answer struct {
	http.ResponseWriter
	control *http.ResponseController
	request *http.Request
	// body is nil for requests without one.
	body    *requestBody
	started bool
}

func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *answer) WriteHeader(status int) {
	if !a.started {
		a.started = true
		a.skipRest()
	}
	a.control.SetWriteDeadline(time.Now().Add(stallTimeout))
	a.ResponseWriter.WriteHeader(status)
}

func (a *answer) Write(p []byte) (written int, err error) {
	if !a.started {
		a.WriteHeader(http.StatusOK)
	}
	for {
		piece := p[:min(len(p), writeSize)]
		a.control.SetWriteDeadline(time.Now().Add(stallTimeout))
		n, err := a.ResponseWriter.Write(piece)
		written += n
		if err != nil || len(piece) == len(p) {
			return written, err
		}
		p = p[n:]
	}
}

// skipRest reads what is left of the request before an answer goes out.
// Browsers look at an answer once they have sent everything, and a connection
// that closes before is to them a server that cannot be reached: nobody would
// learn that the file is too large or that the session ended.
func (a *answer) skipRest() {
	if a.body == nil || a.body.ended {
		return
	}
	if a.request.Header.Get("Expect") != "" {
		// This client asks before it sends the body: the answer is no.
		a.control.SetReadDeadline(time.Now())
		return
	}
	io.CopyN(io.Discard, a.body, leftoverSize)
}

// requestBody is the body of every request that has one.
type requestBody struct {
	io.ReadCloser
	control *http.ResponseController
	// until, when set, is the time by which everything must have arrived.
	until time.Time
	// ended: there is no more to read, or it does not come.
	ended bool
}

func (b *requestBody) Read(p []byte) (int, error) {
	deadline := time.Now().Add(stallTimeout)
	if !b.until.IsZero() && b.until.Before(deadline) {
		deadline = b.until
	}
	b.control.SetReadDeadline(deadline)
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		// From here on net/http waits on the connection to notice that the
		// client went away: a deadline would look like that.
		b.control.SetReadDeadline(time.Time{})
	}
	b.ended = b.ended || err != nil
	return n, err
}

// takeTime lets a request take as long as it needs, while it keeps coming.
func takeTime(r *http.Request) {
	if b, ok := r.Body.(*requestBody); ok {
		b.until = time.Time{}
	}
}

// protect gives next clients that cannot hold the server by being slow, and
// keeps a panic to the request it happened in.
func protect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		control := http.NewResponseController(w)
		a := &answer{ResponseWriter: w, control: control, request: r}
		if r.Body != nil && r.Body != http.NoBody {
			a.body = &requestBody{ReadCloser: r.Body, control: control, until: time.Now().Add(strangerTimeout)}
			r.Body = a.body
		}
		// The one of the last answer on this connection ran out.
		control.SetWriteDeadline(time.Time{})
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				// Not the query: it names folders and messages.
				slog.Error("panic while answering a request", "path", r.URL.Path, "panic", p, "stack", string(debug.Stack()))
				if a.started {
					// Half an answer must not look like a whole one.
					panic(http.ErrAbortHandler)
				}
				fail(a, r, apperr.NewInternal("Something went wrong."))
			}
			if !a.started {
				a.WriteHeader(http.StatusOK)
			}
		}()
		next.ServeHTTP(a, r)
	})
}

// recovered keeps a panic in a goroutine from ending the server; defer it.
func recovered(what string) {
	if p := recover(); p != nil {
		slog.Error("panic while "+what, "panic", p, "stack", string(debug.Stack()))
	}
}

// rejection is the answer to a request that is not what the interface
// sends: plain text for whoever wrote it.
type rejection struct {
	status int
	text   string
}

func (e *rejection) Error() string { return e.text }

func reject(status int, format string, args ...any) error {
	return &rejection{status, fmt.Sprintf(format, args...)}
}

// withStatus is an error answered with a status of its own.
type withStatus struct {
	status int
	error
}

func (e withStatus) Unwrap() error { return e.error }

func statusOf(kind apperr.Kind) int {
	switch kind {
	case apperr.Auth, apperr.SessionExpired:
		return http.StatusUnauthorized
	case apperr.Invalid:
		return http.StatusBadRequest
	case apperr.NotFound:
		return http.StatusNotFound
	case apperr.TooLarge:
		return http.StatusRequestEntityTooLarge
	case apperr.Unsupported:
		return http.StatusNotImplemented
	case apperr.Server:
		return http.StatusUnprocessableEntity
	case apperr.Network, apperr.TLS:
		return http.StatusBadGateway
	}
	return http.StatusInternalServerError
}

// fail answers with an error.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	if e, ok := errors.AsType[*rejection](err); ok {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		send(w, r, e.status, []byte(e.text))
		return
	}
	e := apperr.From(err)
	status := statusOf(e.Kind)
	if s, ok := errors.AsType[withStatus](err); ok {
		status = s.status
	}
	// A client that went away makes its request fail: nothing to tell.
	if status >= 500 && r.Context().Err() == nil {
		slog.Warn(e.Message, "kind", e.Kind, "detail", e.Detail)
	}
	sendJSON(w, r, status, e)
}

// sendJSON answers with a value. Text of messages may not be valid UTF-8: it
// goes with replacement characters.
func sendJSON(w http.ResponseWriter, r *http.Request, status int, value any) {
	body, err := json.Marshal(value, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		slog.Error("could not encode an answer", "path", r.URL.Path, "error", err)
		status = http.StatusInternalServerError
		body, _ = json.Marshal(apperr.NewInternal("Could not encode the answer."))
	}
	w.Header().Set("Content-Type", "application/json")
	send(w, r, status, body)
}

// readBody reads a request of at most limit bytes.
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	tooLong := reject(http.StatusRequestEntityTooLarge, "Failed to buffer the request body: length limit exceeded")
	if r.ContentLength > limit {
		return nil, tooLong
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return body, nil
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return nil, tooLong
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil, reject(http.StatusRequestTimeout, "Failed to buffer the request body: it took too long")
	}
	return nil, reject(http.StatusBadRequest, "Failed to buffer the request body: %v", err)
}

// readJSON reads a request into a T, whose required fields are checked by
// its own UnmarshalJSON.
func readJSON[T any](w http.ResponseWriter, r *http.Request, limit int64) (v T, err error) {
	if !isJSON(r.Header.Get("Content-Type")) {
		return v, reject(http.StatusUnsupportedMediaType, "Expected request with `Content-Type: application/json`")
	}
	body, err := readBody(w, r, limit)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(body, &v); err != nil {
		if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
			return v, reject(http.StatusBadRequest, "Failed to parse the request body as JSON: %v", err)
		}
		return v, reject(http.StatusUnprocessableEntity, "Failed to deserialize the JSON body into the target type: %s", mismatch(err))
	}
	return v, nil
}

// mismatch is what a request's JSON has wrong, without the names of Go
// types.
func mismatch(err error) string {
	for {
		e, ok := errors.AsType[*json.SemanticError](err)
		if !ok {
			return err.Error()
		}
		if e.Err == nil {
			return fmt.Sprintf("unexpected %s at %q", e.JSONKind, e.JSONPointer)
		}
		err = e.Err
	}
}

func isJSON(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return err == nil && (mediaType == "application/json" || strings.HasPrefix(mediaType, "application/") && strings.HasSuffix(mediaType, "+json"))
}

// queryText is a parameter every request must have, once.
func queryText(r *http.Request, name string) (string, error) {
	v, ok, err := queryOptional(r, name)
	if err == nil && !ok {
		err = reject(http.StatusBadRequest, "Failed to deserialize query string: missing field `%s`", name)
	}
	return v, err
}

func queryOptional(r *http.Request, name string) (v string, ok bool, err error) {
	values := r.URL.Query()[name]
	switch len(values) {
	case 0:
		return "", false, nil
	case 1:
		return values[0], true, nil
	}
	return "", false, reject(http.StatusBadRequest, "Failed to deserialize query string: duplicate field `%s`", name)
}

// queryMessage reads the folder and the UID of a message.
func queryMessage(r *http.Request) (folder string, uid uint32, err error) {
	if folder, err = queryText(r, "folder"); err != nil {
		return "", 0, err
	}
	text, err := queryText(r, "uid")
	if err != nil {
		return "", 0, err
	}
	n, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return "", 0, reject(http.StatusBadRequest, "Failed to deserialize query string: uid: not a number")
	}
	return folder, uint32(n), nil
}
