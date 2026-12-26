package updater

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpproxy"
)

const userAgent = "LowMail-updater"

// newClient is the client of manifests and packages. As the Tauri updater
// did, it goes through the proxy of the environment or, without one, of the
// system's settings: in some networks GitHub is not reached otherwise.
func newClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	transport.Proxy = func(r *http.Request) (*url.URL, error) {
		// Read for each connection: laptops change networks.
		return mergeProxies(httpproxy.FromEnvironment(), systemProxy).ProxyFunc()(r.URL)
	}
	return &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return checkURL(r.URL)
	}}
}

// checkURL refuses addresses that are not https. The signature protects the
// package; https also keeps others from seeing or withholding it.
func checkURL(u *url.URL) error {
	if u.Host == "" {
		return fmt.Errorf("invalid update URL %q", u)
	}
	if u.Scheme == "https" {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "http" && ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("the update URL %q is not https", u)
}

func request(r *http.Request, accept string) *http.Request {
	r.Header.Set("Accept", accept)
	r.Header.Set("User-Agent", userAgent)
	return r
}

// mergeProxies fills in what the environment does not say from the system's
// settings.
func mergeProxies(env *httpproxy.Config, system func() httpproxy.Config) *httpproxy.Config {
	if env.HTTPSProxy != "" {
		return env
	}
	from := system()
	env.HTTPSProxy = from.HTTPSProxy
	if env.HTTPProxy == "" {
		env.HTTPProxy = from.HTTPProxy
	}
	if env.NoProxy == "" {
		env.NoProxy = from.NoProxy
	}
	return env
}

// windowsProxy reads the ProxyServer and ProxyOverride values of Internet
// Settings: "host:port" for every protocol, or "http=host:port;https=...";
// exceptions separated by semicolons, "*.example.com" and "<local>" among them.
func windowsProxy(server, override string) httpproxy.Config {
	var c httpproxy.Config
	for entry := range strings.SplitSeq(server, ";") {
		entry = strings.TrimSpace(entry)
		protocol, address, ok := strings.Cut(entry, "=")
		switch {
		case !ok:
			if c.HTTPSProxy == "" {
				c.HTTPSProxy = entry
			}
			if c.HTTPProxy == "" {
				c.HTTPProxy = entry
			}
		case strings.EqualFold(protocol, "https"):
			c.HTTPSProxy = address
		case strings.EqualFold(protocol, "http"):
			c.HTTPProxy = address
		}
	}
	var none []string
	for entry := range strings.SplitSeq(override, ";") {
		if entry = noProxy(entry); entry != "" {
			none = append(none, entry)
		}
	}
	c.NoProxy = strings.Join(none, ",")
	return c
}

// noProxy writes an exception of the system's settings as NO_PROXY does.
func noProxy(entry string) string {
	entry = strings.TrimSpace(entry)
	if strings.EqualFold(entry, "<local>") {
		return ""
	}
	if entry == "*" {
		return entry
	}
	return strings.TrimPrefix(entry, "*")
}

// macProxy reads what `scutil --proxy` prints:
//
//	<dictionary> {
//	  ExceptionsList : <array> {
//	    0 : *.local
//	  }
//	  HTTPSEnable : 1
//	  HTTPSPort : 8080
//	  HTTPSProxy : proxy.example
//	}
func macProxy(output string) httpproxy.Config {
	values := map[string]string{}
	var none []string
	inExceptions := false
	for line := range strings.Lines(output) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " : ")
		switch {
		case inExceptions && !ok:
			inExceptions = false
		case inExceptions:
			if value = noProxy(value); value != "" {
				none = append(none, value)
			}
		case ok && name == "ExceptionsList":
			inExceptions = true
		case ok:
			values[name] = value
		}
	}
	proxy := func(protocol string) string {
		host := values[protocol+"Proxy"]
		if values[protocol+"Enable"] != "1" || host == "" {
			return ""
		}
		if port := values[protocol+"Port"]; port != "" {
			return net.JoinHostPort(host, port)
		}
		return host
	}
	return httpproxy.Config{HTTPProxy: proxy("HTTP"), HTTPSProxy: proxy("HTTPS"), NoProxy: strings.Join(none, ",")}
}
