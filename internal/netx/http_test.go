package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// quietServer is a test server whose log (failed handshakes) goes nowhere.
func quietServer(t *testing.T, https bool, h http.HandlerFunc) *httptest.Server {
	s := httptest.NewUnstartedServer(h)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	if https {
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

// untouched is a server that must never be connected to.
func untouched(t *testing.T) (port string) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		l.(*net.TCPListener).SetDeadline(time.Now().Add(50 * time.Millisecond))
		if c, err := l.Accept(); err == nil {
			c.Close()
			t.Error("a connection was made")
		}
		l.Close()
	})
	_, port, _ = net.SplitHostPort(l.Addr().String())
	return port
}

func TestStrictPostNeverReachesLocalServers(t *testing.T) {
	port := untouched(t)
	for _, address := range []string{
		"http://127.0.0.1:" + port + "/u", "https://127.0.0.1:" + port + "/u", "https://localhost:" + port + "/u",
		"https://2130706433:" + port + "/u", "https://u:p@example.com/", "not a url",
	} {
		err := PostOneClick(t.Context(), address, Strict)
		e := wantError(t, err, apperr.Invalid, "LowMail only sends unsubscribe requests to public HTTPS addresses.")
		if e.Detail == "" {
			t.Error("no detail")
		}
		_, _, err = GetPublic(t.Context(), address, Strict, 10)
		wantError(t, err, apperr.Invalid, "Keys are only looked up at public HTTPS addresses.")
	}
}

func TestClientDialsOnlyWhatItChecked(t *testing.T) {
	// Plain http allowed, private addresses not: the text of the address
	// tells nothing, so only the client's own check can stop it (as for a
	// redirect, or a DNS answer that changed).
	port := untouched(t)
	client := NewHTTPClient(HTTPOptions{ConnectTimeout: 5 * time.Second})
	for _, host := range []string{"localhost", "127.0.0.1", "[::1]"} {
		_, err := client.Get("http://" + host + ":" + port + "/u")
		if !errors.Is(err, PrivateAddress) {
			t.Errorf("%s: %v", host, err)
		}
	}
	err := PostOneClick(t.Context(), "http://localhost:"+port+"/u", Guard{AllowHTTP: true})
	if e := wantError(t, err, apperr.Invalid, "LowMail only sends"); e.Detail != string(PrivateAddress) {
		t.Error(e.Detail)
	}
}

func TestAllowedAddresses(t *testing.T) {
	useDNS(t, map[string][]string{
		"mixed.example.": {"mixed.example. 60 IN A 10.0.0.1", "mixed.example. 60 IN A 93.184.216.34", "mixed.example. 60 IN AAAA ::1"},
		"inner.example.": {"inner.example. 60 IN A 192.168.0.1"},
	})
	got, err := allowedAddresses(t.Context(), "mixed.example", false)
	if err != nil || len(got) != 1 || got[0].String() != "93.184.216.34" {
		t.Errorf("only the public address stays: %v %v", got, err)
	}
	if got, err = allowedAddresses(t.Context(), "mixed.example", true); err != nil || len(got) != 3 {
		t.Errorf("all allowed: %v %v", got, err)
	}
	if _, err = allowedAddresses(t.Context(), "inner.example", false); err != PrivateAddress {
		t.Error(err)
	}
	err = PostOneClick(t.Context(), "https://inner.example/u", Strict)
	wantError(t, err, apperr.Invalid, "LowMail only sends unsubscribe requests to public HTTPS addresses.")
	err = PostOneClick(t.Context(), "https://gone.example/u", Strict)
	wantError(t, err, apperr.Network, "The server name gone.example could not be looked up.")
}

func TestPostsOneClickAndFollowsRedirects(t *testing.T) {
	type seen struct {
		line, body string
		header     http.Header
	}
	var mu sync.Mutex
	var requests []seen
	s := quietServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		requests = append(requests, seen{r.Method + " " + r.RequestURI + " " + r.Proto, string(body), r.Header.Clone()})
		mu.Unlock()
		http.SetCookie(w, &http.Cookie{Name: "track", Value: "1"})
		if r.URL.Path == "/unsubscribe" {
			w.Header().Set("Location", "/done")
			w.WriteHeader(http.StatusTemporaryRedirect)
		}
	})
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	if err := PostOneClick(t.Context(), s.URL+"/unsubscribe?u=alice&t=XyZ", LocalTest); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0].line != "POST /unsubscribe?u=alice&t=XyZ HTTP/1.1" || requests[1].line != "POST /done HTTP/1.1" {
		t.Fatalf("307 keeps the POST: %+v", requests)
	}
	for _, r := range requests {
		if r.body != "List-Unsubscribe=One-Click" || r.header.Get("Content-Type") != "application/x-www-form-urlencoded" ||
			!strings.HasPrefix(r.header.Get("User-Agent"), "LowMail/") || r.header.Get("Accept") != "*/*" {
			t.Errorf("request %+v", r)
		}
		for _, private := range []string{"Cookie", "Authorization", "Referer", "Proxy-Authorization", "Accept-Encoding"} {
			if v, ok := r.header[private]; ok {
				t.Errorf("%s must not be sent: %q", private, v)
			}
		}
	}
}

func TestRedirectsAreReadLikeABrowserDoes(t *testing.T) {
	status, target, got := 0, "", ""
	s := quietServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/list/u" {
			w.Header()["Location"] = []string{target}
			w.WriteHeader(status)
			return
		}
		body, _ := io.ReadAll(r.Body)
		got = fmt.Sprintf("%s http://%s%s %s%s", r.Method, r.Host, r.RequestURI, r.Header.Get("Content-Type"), body)
	})
	const form = " application/x-www-form-urlencoded" + OneClick
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(s.URL, "http://"))
	for _, c := range []struct {
		status       int
		target, want string
	}{
		{308, "/done?name=John Doe&t='x'", "POST " + s.URL + "/done?name=John%20Doe&t=%27x%27" + form},
		{307, "/a%2Fb|c 50%", "POST " + s.URL + "/a%2Fb%7Cc%2050%25" + form},
		{307, "http://2130706433:" + port, "POST " + s.URL + "/" + form},
		{301, "done?é", "GET " + s.URL + "/list/done?%C3%A9 "},
		{302, "../done#x", "GET " + s.URL + "/done "},
		{303, "/done", "GET " + s.URL + "/done "},
	} {
		status, target, got = c.status, c.target, ""
		err := PostOneClick(t.Context(), s.URL+"/list/u", LocalTest)
		if err != nil || got != c.want {
			t.Errorf("%d %s:\n got %q\nwant %q, %v", c.status, c.target, got, c.want, err)
		}
	}
	// Without an address to go to, the answer is what it is.
	for _, target = range []string{"", "http://[bad/"} {
		status = 302
		err := PostOneClick(t.Context(), s.URL+"/list/u", LocalTest)
		if e := wantError(t, err, apperr.Server, "The sender did not accept the unsubscribe request."); e.Detail != "HTTP 302 Found" {
			t.Errorf("%q: %+v", target, e)
		}
	}
}

func TestRefusesBadRedirectsAndReportsErrors(t *testing.T) {
	var requests atomic.Int32
	target := "ftp://files.example/x"
	s := quietServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/away":
			w.Header().Set("Location", target)
			w.WriteHeader(http.StatusFound)
		case "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusTemporaryRedirect)
		}
	})
	post := func(path string) error { return PostOneClick(t.Context(), s.URL+path, LocalTest) }
	if e := wantError(t, post("/away"), apperr.Invalid, "LowMail only sends"); e.Detail != string(NotHTTPS) {
		t.Error(e.Detail)
	}
	target = "http://user:pw@" + strings.TrimPrefix(s.URL, "http://")
	if e := wantError(t, post("/away"), apperr.Invalid, "LowMail only sends"); e.Detail != string(WithCredentials) {
		t.Error(e.Detail)
	}
	if e := wantError(t, post("/broken"), apperr.Server, "The sender did not accept the unsubscribe request."); e.Detail != "HTTP 500 Internal Server Error" {
		t.Error(e.Detail)
	}
	requests.Store(0)
	if e := wantError(t, post("/loop"), apperr.Server, "The sender's page redirected too many times."); e.Detail != "too many redirects" {
		t.Error(e.Detail)
	}
	if n := requests.Load(); n != 4 {
		t.Errorf("%d requests, want the first and three redirects", n)
	}
}

func TestRedirectToPrivateAddress(t *testing.T) {
	port := untouched(t)
	target := ""
	s := quietServer(t, false, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target, http.StatusFound) })
	// The first server stands for a public one.
	first := true
	client := NewHTTPClient(HTTPOptions{CheckRedirect: func(req *http.Request, _ []*http.Request) error {
		return Guard{AllowHTTP: true}.CheckURL(req.URL)
	}})
	inner := client.Transport.(transport).Transport
	guarded := inner.DialContext
	inner.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if first {
			first = false
			return net.Dial(network, addr)
		}
		return guarded(ctx, network, addr)
	}
	for _, target = range []string{"http://127.0.0.1:" + port, "http://localhost:" + port} {
		first = true
		inner.CloseIdleConnections()
		if _, err := client.Get(s.URL); !errors.Is(err, PrivateAddress) {
			t.Errorf("%s: %v", target, err)
		}
	}
}

func TestGetPublic(t *testing.T) {
	s := quietServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/key":
			io.WriteString(w, "0123456789")
		case "/moved":
			http.Redirect(w, r, "/key", http.StatusFound)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	for _, path := range []string{"/key", "/moved"} {
		if body, found, err := GetPublic(t.Context(), s.URL+path, LocalTest, 10); string(body) != "0123456789" || !found || err != nil {
			t.Errorf("%s: %q %v %v", path, body, found, err)
		}
	}
	for _, path := range []string{"/gone", "/nothing"} {
		if body, found, err := GetPublic(t.Context(), s.URL+path, LocalTest, 10); body != nil || found || err != nil {
			t.Errorf("%s: %q %v %v", path, body, found, err)
		}
	}
	_, _, err := GetPublic(t.Context(), s.URL+"/key", LocalTest, 9)
	wantError(t, err, apperr.TooLarge, "The key directory sent too much data.")
	_, _, err = GetPublic(t.Context(), s.URL+"/forbidden", LocalTest, 9)
	if e := wantError(t, err, apperr.Server, "The key directory refused the request."); e.Detail != "HTTP 403 Forbidden" {
		t.Error(e.Detail)
	}
	// The certificate counts, too.
	_, _, err = GetPublic(t.Context(), s.URL+"/key", Guard{AllowPrivate: true}, 10)
	if e := wantError(t, err, apperr.Network, "The key directory could not be reached."); !strings.Contains(e.Detail, "certificate") {
		t.Error(e.Detail)
	}
	err = PostOneClick(t.Context(), s.URL+"/key", Guard{AllowPrivate: true})
	wantError(t, err, apperr.Network, "Could not reach the sender's server.")
}

func TestHTTPClient(t *testing.T) {
	var header http.Header
	s := quietServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		http.Redirect(w, r, "/next", http.StatusFound)
	})
	client := NewHTTPClient(HTTPOptions{AllowPrivate: true})
	defer client.CloseIdleConnections()
	resp, err := client.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Error("redirects are not followed unless asked:", resp.Status)
	}
	if _, ok := header["User-Agent"]; ok {
		t.Errorf("no user agent was asked for: %q", header)
	}

	client = NewHTTPClient(HTTPOptions{AllowPrivate: true, UserAgent: UserAgent})
	defer client.CloseIdleConnections()
	req, _ := http.NewRequest("PROPFIND", s.URL, nil)
	req.Header.Set("Accept", "text/xml")
	if resp, err = client.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if header.Get("User-Agent") != UserAgent || header.Get("Accept") != "text/xml" || len(req.Header) != 1 {
		t.Errorf("got %q, the request has %q", header, req.Header)
	}
}

func TestTimeouts(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	s := quietServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	})
	host, port := listen(t, func(net.Conn) { <-stop })
	silent := net.JoinHostPort(host, itoa(port))
	for name, get := range map[string]func() error{
		"answer": func() error {
			_, err := NewHTTPClient(HTTPOptions{AllowPrivate: true, Timeout: 30 * time.Millisecond}).Get(s.URL)
			return err
		},
		"TLS": func() error {
			_, err := NewHTTPClient(HTTPOptions{AllowPrivate: true, ConnectTimeout: 30 * time.Millisecond}).Get("https://" + silent)
			return err
		},
	} {
		if err := get(); !IsTimeout(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	e := wantError(t, PostOneClick(ctx, s.URL, LocalTest), apperr.Network, "The sender's server did not answer in time.")
	if e.Detail != "no answer within 15 s" {
		t.Error(e.Detail)
	}
	_, _, err := GetPublic(ctx, s.URL, LocalTest, 1)
	if e := wantError(t, err, apperr.Network, "The key directory could not be reached."); e.Detail != "no answer within 15 s" {
		t.Error(e.Detail)
	}
	if IsTimeout(nil) || IsTimeout(PrivateAddress) {
		t.Error("not timeouts")
	}
}

func TestHTTPStatus(t *testing.T) {
	for code, want := range map[int]string{
		404: "HTTP 404 Not Found", 413: "HTTP 413 Payload Too Large", 414: "HTTP 414 URI Too Long",
		416: "HTTP 416 Range Not Satisfiable", 599: "HTTP 599 <unknown status code>",
	} {
		if got := HTTPStatus(code); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
