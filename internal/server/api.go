package server

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/server/push"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/vcard"
	"github.com/LowBloat/LowMail/internal/webui"
)

const (
	sessionCookie = "lowmail_session"
	// csrfHeader must be on every request that changes something. Browsers
	// do not let other sites set it without a CORS preflight, which this
	// server never answers, so it blocks cross-site request forgery.
	csrfHeader = "X-Lowmail"

	// maxLogin keeps the addresses the login limiter remembers short.
	maxLogin = 16 << 10
	// maxSmall is for requests that are a few fields.
	maxSmall = 1 << 20
	// maxCall: drafts carry pasted images inline, so messages can be large.
	maxCall = 48 << 20
	// maxUpload is one file of the largest size and what goes around it.
	maxUpload = service.MaxUpload + 1<<20

	// keepAlive is how often an event stream without events sends a comment,
	// before proxies take it for dead.
	keepAlive = 15 * time.Second
	// lastEvents is how long a stream goes on after the server stopped, for
	// what the held messages sent on the way out had to say.
	lastEvents = time.Second
)

// mailClient is what the web server uses of a service.Client.
type mailClient interface {
	push.Client
	Info() service.AccountInfo
	Dispatch(ctx context.Context, method string, params jsontext.Value) (any, error)
	AddUpload(filename, contentType string, data []byte) (model.Upload, error)
	Attachment(ctx context.Context, folder string, uid uint32, part string) (service.File, error)
	Raw(ctx context.Context, folder string, uid uint32) ([]byte, error)
	Close()
}

// handler answers one API request; an error it returns becomes the answer.
type handler func(w http.ResponseWriter, r *http.Request) error

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()
	for path, h := range map[string]handler{
		"/api/config":              s.publicConfig,
		"/api/oauth/start":         s.oauthStart,
		"/api/oauth/callback":      s.oauthCallback,
		"/api/session":             s.signedIn(s.sessionInfo),
		"/api/events":              s.signedIn(s.events),
		"/api/download/attachment": s.signedIn(s.downloadAttachment),
		"/api/download/message":    s.signedIn(s.downloadMessage),
		"/api/download/contacts":   s.signedIn(s.downloadContacts),
		"/api/push/key":            s.signedIn(s.pushKey),
	} {
		mux.Handle(path, api(http.MethodGet, h))
	}
	for path, h := range map[string]handler{
		"/api/login":            s.login,
		"/api/logout":           s.logout,
		"/api/rpc/{method}":     s.signedIn(s.call),
		"/api/upload":           s.signedIn(s.upload),
		"/api/push/status":      s.signedIn(s.pushStatus),
		"/api/push/subscribe":   s.signedIn(s.pushSubscribe),
		"/api/push/unsubscribe": s.signedIn(s.pushUnsubscribe),
	} {
		mux.Handle(path, api(http.MethodPost, h))
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			notAllowed(w, "GET,HEAD")
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		send(w, r, http.StatusOK, []byte("ok"))
	})
	return protect(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), interest-cohort=()")
		// Everything the API does not have is the interface's. Asked first:
		// the mux would redirect paths like //, to addresses that are wrong
		// behind a proxy that serves the webmail in a subfolder.
		if _, pattern := mux.Handler(r); pattern == "" || strings.Contains(r.URL.Path, "//") || strings.Contains(r.URL.Path, "/.") {
			s.assets.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	}))
}

// api makes the handler of an API path, which takes one method.
func api(method string, h handler) http.Handler {
	allowed := method
	if method == http.MethodGet {
		allowed = "GET,HEAD"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
		default:
			if _, ok := r.Header[csrfHeader]; !ok {
				fail(w, r, withStatus{http.StatusForbidden, apperr.NewInvalid("Missing request header.")})
				return
			}
		}
		if r.Method != method && !(method == http.MethodGet && r.Method == http.MethodHead) {
			notAllowed(w, allowed)
			return
		}
		if err := h(w, r); err != nil {
			fail(w, r, err)
		}
	})
}

// signedIn gives the request's session to h; without one the request ends
// here, before anything of its body is looked at.
func (s *Server) signedIn(h func(w http.ResponseWriter, r *http.Request, id string, sess *session) error) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if c, err := r.Cookie(sessionCookie); err == nil {
			if sess := s.sessions.get(c.Value, s.config.SessionIdle); sess != nil {
				takeTime(r)
				return h(w, r, c.Value, sess)
			}
		}
		return apperr.New(apperr.SessionExpired, "Your session ended. Sign in again.")
	}
}

// clientIP is who counts for the sign-in rate limit.
func (s *Server) clientIP(r *http.Request) netip.Addr {
	if s.config.TrustProxy {
		// The last entry is the one our proxy added (in the same line or in
		// one of its own); earlier ones come from the client.
		forwarded := strings.Join(r.Header.Values("X-Forwarded-For"), ",")
		if ip, err := netip.ParseAddr(strings.TrimSpace(forwarded[strings.LastIndexByte(forwarded, ',')+1:])); err == nil {
			return ip.Unmap()
		}
	}
	peer, _ := netip.ParseAddrPort(r.RemoteAddr)
	return peer.Addr().Unmap()
}

func (s *Server) publicConfig(w http.ResponseWriter, r *http.Request) error {
	sendJSON(w, r, http.StatusOK, struct {
		ProductName string         `json:"productName"`
		Domain      *string        `json:"domain"`
		Version     string         `json:"version"`
		Filters     bool           `json:"filters"`
		Push        bool           `json:"push"`
		OAuth       []providerInfo `json:"oauth"`
	}{s.config.ProductName, model.Text(s.config.DefaultDomain), webui.Version(), s.config.Sieve != nil, s.push != nil, s.oauth.info()})
	return nil
}

type loginRequest struct{ email, password string }

func (l *loginRequest) UnmarshalJSON(b []byte) error {
	var in struct {
		Email    *string `json:"email"`
		Password *string `json:"password"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	if in.Email == nil {
		return errors.New("missing field `email`")
	}
	if in.Password == nil {
		return errors.New("missing field `password`")
	}
	*l = loginRequest{*in.Email, *in.Password}
	return nil
}

type accountAnswer struct {
	Account service.AccountInfo `json:"account"`
}

var (
	errRestarting = apperr.New(apperr.Network, "The server is restarting. Try again in a moment.")

	errTooMany error = withStatus{http.StatusTooManyRequests, apperr.New(apperr.Auth, "Too many failed attempts. Wait a few minutes and try again.")}
)

// limitedSignIn signs in to the mail server, or is errTooMany.
func (s *Server) limitedSignIn(ctx context.Context, ip netip.Addr, o service.Options) (client mailClient, err error) {
	if !s.limiter.begin(ctx, ip, o.Owner) {
		return nil, errTooMany
	}
	// Until there is an answer, and if signing in panics.
	err = apperr.NewInternal("Something went wrong.")
	defer func() { s.limiter.end(ip, o.Owner, err) }()
	client, err = s.signIn(ctx, o)
	return client, err
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	body, err := readJSON[loginRequest](w, r, maxLogin)
	if err != nil {
		return err
	}
	if s.stopping.Load() {
		return errRestarting
	}
	email, err := s.config.normalizeLogin(body.email)
	if err != nil {
		return err
	}
	ip := s.clientIP(r)
	if body.password == "" {
		return apperr.NewInvalid("Enter your password.")
	}
	client, err := s.limitedSignIn(r.Context(), ip, s.options(s.config.accountFor(email), oauth.WithPassword(body.password), email))
	if err == errTooMany {
		return err
	}
	if err != nil {
		if e := apperr.From(err); e.Kind == apperr.Auth {
			slog.Info("sign-in failed", "user", email, "ip", ip)
		} else if r.Context().Err() == nil {
			slog.Warn("could not reach the mail server: "+e.Message, "user", email, "detail", e.Detail)
		}
		return err
	}
	slog.Info("signed in", "user", email, "ip", ip)
	info := client.Info()
	if !s.startSession(w, r, client, email) {
		return errRestarting
	}
	sendJSON(w, r, http.StatusOK, accountAnswer{info})
	return nil
}

// startSession makes the session of a signed-in client and sets its cookie;
// false, with the client closed, when the server is stopping.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, client mailClient, email string) bool {
	id, ok := s.sessions.create(client, email)
	if !ok {
		client.Close()
		return false
	}
	if s.push != nil {
		s.push.Follow(client)
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: s.secure(r),
	})
	return true
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.sessions.remove(c.Value)
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1})
	}
	return done(w, r)
}

func done(w http.ResponseWriter, r *http.Request) error {
	sendJSON(w, r, http.StatusOK, struct{}{})
	return nil
}

func (s *Server) sessionInfo(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	sendJSON(w, r, http.StatusOK, accountAnswer{sess.client.Info()})
	return nil
}

// call runs a method of the engine.
func (s *Server) call(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	params := jsontext.Value("{}")
	if r.Header.Get("Content-Type") != "" {
		body, err := readJSON[jsontext.Value](w, r, maxCall)
		if err != nil {
			return err
		}
		if string(body) != "null" {
			params = body
		}
	}
	answer, err := sess.client.Dispatch(r.Context(), r.PathValue("method"), params)
	if err != nil {
		return err
	}
	sendJSON(w, r, http.StatusOK, answer)
	return nil
}

// events streams the account's events (server-sent events) while the tab is
// open, which also keeps the session alive.
func (s *Server) events(w http.ResponseWriter, r *http.Request, id string, sess *session) error {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	if r.Method == http.MethodHead {
		return nil
	}
	events, cancel := sess.client.Subscribe()
	defer cancel()
	sess.client.StartWatching()

	control := http.NewResponseController(w)
	write := func(text string) bool {
		_, err := io.WriteString(w, text)
		return err == nil && control.Flush() == nil
	}
	tell := func(event model.MailEvent) bool {
		data, err := json.Marshal(event, jsontext.AllowInvalidUTF8(true))
		if err != nil {
			slog.Error("could not encode an event", "type", event.EventType(), "error", err)
			return true
		}
		return write("data: " + string(data) + "\n\n")
	}
	if !write(": ping\n\n") {
		return nil
	}
	ping := time.NewTicker(keepAlive)
	defer ping.Stop()
	for {
		select {
		case event, ok := <-events:
			if !ok {
				// The session ended. The tab hears of it from its next
				// request; until then it is not offline.
				events = nil
			} else if !tell(event) {
				return nil
			}
		case <-ping.C:
			s.sessions.touch(id)
			if !write(": ping\n\n") {
				return nil
			}
		case <-r.Context().Done():
			return nil
		case <-s.stopped:
			// The sessions are closed: the outcome of the held messages sent
			// on the way out still gets through.
			limit := time.After(lastEvents)
			for events != nil {
				select {
				case event, ok := <-events:
					if !ok || !tell(event) {
						return nil
					}
				case <-limit:
					return nil
				}
			}
			return nil
		}
	}
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	tooLarge := apperr.New(apperr.TooLarge, "The file is too large or the upload was interrupted.")
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return reject(http.StatusBadRequest, "Invalid `boundary` for `multipart/form-data` request")
	}
	if r.ContentLength > maxUpload {
		return tooLarge.WithDetail("the request is larger than the limit")
	}
	form := multipart.NewReader(http.MaxBytesReader(w, r.Body, maxUpload), params["boundary"])
	var uploads []model.Upload
	for {
		part, err := form.NextRawPart()
		// Not errors.Is: a request that ends too early wraps an EOF.
		if err == io.EOF {
			break
		}
		if err != nil {
			return apperr.NewInvalid("The upload was interrupted.").WithDetail(err.Error())
		}
		// Not part.FileName, which leaves some names out and changes others.
		_, disposition, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name, ok := disposition["filename"]
		if !ok {
			name = "file"
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return tooLarge.WithDetail(err.Error())
		}
		upload, err := sess.client.AddUpload(strings.ToValidUTF8(name, "\uFFFD"), part.Header.Get("Content-Type"), data)
		if err != nil {
			return err
		}
		uploads = append(uploads, upload)
	}
	sendJSON(w, r, http.StatusOK, struct {
		Uploads []model.Upload `json:"uploads"`
	}{uploads})
	return nil
}

// disposition is a Content-Disposition for any file name: an ASCII one for
// old browsers, and the real one in the way of RFC 5987.
func disposition(kind, filename string) string {
	var ascii, encoded strings.Builder
	for _, c := range strings.ToValidUTF8(filename, "\uFFFD") {
		if c >= ' ' && c <= '~' && c != '"' && c != '\\' {
			ascii.WriteRune(c)
		} else {
			ascii.WriteByte('_')
		}
		if c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			encoded.WriteRune(c)
			continue
		}
		for _, b := range utf8.AppendRune(nil, c) {
			fmt.Fprintf(&encoded, "%%%02X", b)
		}
	}
	return kind + `; filename="` + ascii.String() + `"; filename*=UTF-8''` + encoded.String()
}

// previewTypes are the types a browser may show instead of saving, besides
// audio/* and video/*.
var previewTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/bmp": true, "application/pdf": true, "text/plain": true,
}

// sendFile answers with a file of a message. Whatever the message says it
// is, it never runs as a page of this origin.
func sendFile(w http.ResponseWriter, r *http.Request, file service.File, inline bool) {
	contentType := netx.LowerASCII(file.ContentType)
	inline = inline && (previewTypes[contentType] || strings.HasPrefix(contentType, "audio/") || strings.HasPrefix(contentType, "video/"))
	kind, served := "attachment", "application/octet-stream"
	if inline {
		kind = "inline"
		if contentType == "text/plain" {
			served = "text/plain; charset=utf-8"
		} else if !strings.ContainsFunc(contentType, func(c rune) bool { return c < ' ' || c > '~' }) {
			served = contentType
		}
	}
	h := w.Header()
	h.Set("Content-Type", served)
	h.Set("Content-Disposition", disposition(kind, file.Name))
	// The viewer browsers have for PDF does not work in a sandbox.
	if contentType != "application/pdf" {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'; img-src data:; media-src 'self'; style-src 'unsafe-inline'")
	}
	sendAs(w, r, http.StatusOK, file.Data, compressible(contentType))
}

func (s *Server) downloadAttachment(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	folder, uid, err := queryMessage(r)
	if err != nil {
		return err
	}
	part, err := queryText(r, "part")
	if err != nil {
		return err
	}
	inline, asked, err := queryOptional(r, "inline")
	if err != nil {
		return err
	}
	n, err := strconv.ParseUint(inline, 10, 8)
	if asked && err != nil {
		return reject(http.StatusBadRequest, "Failed to deserialize query string: inline: not a number")
	}
	file, err := sess.client.Attachment(r.Context(), folder, uid, part)
	if err != nil {
		return err
	}
	sendFile(w, r, file, n == 1)
	return nil
}

func (s *Server) downloadMessage(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	folder, uid, err := queryMessage(r)
	if err != nil {
		return err
	}
	raw, err := sess.client.Raw(r.Context(), folder, uid)
	if err != nil {
		return err
	}
	sendFile(w, r, service.File{Name: service.EMLName(raw), ContentType: "message/rfc822", Data: raw}, false)
	return nil
}

func (s *Server) downloadContacts(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	contacts, err := sess.client.Store().Contacts(sess.client.Owner(), "", false, 100_000)
	if err != nil {
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "text/vcard; charset=utf-8")
	h.Set("Content-Disposition", disposition("attachment", "contacts.vcf"))
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	send(w, r, http.StatusOK, []byte(vcard.Export(contacts)))
	return nil
}

// pushes is the push sender, unless pushes are off on this server.
func (s *Server) pushes() (*push.Sender, error) {
	if s.push == nil {
		return nil, apperr.NewUnsupported("Notifications with the tab closed are off on this server.")
	}
	return s.push, nil
}

type pushKeyAnswer struct {
	Subscribed *bool  `json:"subscribed,omitzero"`
	PublicKey  string `json:"publicKey"`
}

func (s *Server) pushKey(w http.ResponseWriter, r *http.Request, _ string, _ *session) error {
	sender, err := s.pushes()
	if err != nil {
		return err
	}
	sendJSON(w, r, http.StatusOK, pushKeyAnswer{PublicKey: sender.PublicKey()})
	return nil
}

type endpointRequest struct{ endpoint string }

func (e *endpointRequest) UnmarshalJSON(b []byte) error {
	var in struct {
		Endpoint *string `json:"endpoint"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return err
	}
	if in.Endpoint == nil {
		return errors.New("missing field `endpoint`")
	}
	e.endpoint = *in.Endpoint
	return nil
}

// pushStatus says whether this browser's subscription is the signed-in
// user's.
func (s *Server) pushStatus(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	body, err := readJSON[endpointRequest](w, r, maxSmall)
	if err != nil {
		return err
	}
	sender, err := s.pushes()
	if err != nil {
		return err
	}
	subscribed, err := sender.Subscribed(sess.client.Owner(), body.endpoint)
	if err != nil {
		return err
	}
	sendJSON(w, r, http.StatusOK, pushKeyAnswer{&subscribed, sender.PublicKey()})
	return nil
}

func (s *Server) pushSubscribe(w http.ResponseWriter, r *http.Request, _ string, sess *session) error {
	body, err := readJSON[push.Subscription](w, r, maxSmall)
	if err != nil {
		return err
	}
	sender, err := s.pushes()
	if err != nil {
		return err
	}
	if err := sender.Subscribe(sess.client.Owner(), body); err != nil {
		return err
	}
	// New mail is watched for from now on, even after the tab closes.
	sess.client.StartWatching()
	return done(w, r)
}

func (s *Server) pushUnsubscribe(w http.ResponseWriter, r *http.Request, _ string, _ *session) error {
	body, err := readJSON[endpointRequest](w, r, maxSmall)
	if err != nil {
		return err
	}
	sender, err := s.pushes()
	if err != nil {
		return err
	}
	if err := sender.Unsubscribe(body.endpoint); err != nil {
		return err
	}
	return done(w, r)
}
