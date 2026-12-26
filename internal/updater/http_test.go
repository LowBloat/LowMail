package updater

import (
	"net/url"
	"testing"

	"golang.org/x/net/http/httpproxy"
)

func TestWindowsProxy(t *testing.T) {
	for _, c := range []struct {
		server, override string
		want             httpproxy.Config
	}{
		{"proxy.example:8080", "*.corp.example;10.*;<local>", httpproxy.Config{HTTPProxy: "proxy.example:8080", HTTPSProxy: "proxy.example:8080", NoProxy: ".corp.example,10.*"}},
		{"http=a:1;https=b:2;ftp=c:3", "", httpproxy.Config{HTTPProxy: "a:1", HTTPSProxy: "b:2"}},
		{"socks=c:3", "", httpproxy.Config{}},
		{"", "", httpproxy.Config{}},
	} {
		if got := windowsProxy(c.server, c.override); got != c.want {
			t.Errorf("%q, %q: %+v, want %+v", c.server, c.override, got, c.want)
		}
	}
}

func TestMacProxy(t *testing.T) {
	const output = `<dictionary> {
  ExceptionsList : <array> {
    0 : *.local
    1 : 169.254/16
  }
  FTPPassive : 1
  HTTPEnable : 0
  HTTPProxy : off.example
  HTTPSEnable : 1
  HTTPSPort : 8443
  HTTPSProxy : proxy.example
}
`
	want := httpproxy.Config{HTTPSProxy: "proxy.example:8443", NoProxy: ".local,169.254/16"}
	if got := macProxy(output); got != want {
		t.Errorf("%+v, want %+v", got, want)
	}
	if got := macProxy("<dictionary> {\n}\n"); got != (httpproxy.Config{}) {
		t.Errorf("no proxy: %+v", got)
	}
}

func TestMergeProxies(t *testing.T) {
	system := func() httpproxy.Config { return windowsProxy("system:1", "*.corp.example") }
	target, _ := url.Parse("https://github.com/x")
	for _, c := range []struct {
		env  httpproxy.Config
		want string
	}{
		{httpproxy.Config{}, "http://system:1"},
		{httpproxy.Config{HTTPSProxy: "http://env:2"}, "http://env:2"},
		{httpproxy.Config{NoProxy: "github.com"}, "<nil>"},
	} {
		got, err := mergeProxies(&c.env, system).ProxyFunc()(target)
		if err != nil {
			t.Fatal(err)
		}
		shown := "<nil>"
		if got != nil {
			shown = got.String()
		}
		if shown != c.want {
			t.Errorf("%+v: %s, want %s", c.env, shown, c.want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	for address, ok := range map[string]bool{
		"https://github.com/x": true, "http://127.0.0.1:80/x": true, "http://github.com/x": false,
		"http://localhost.example/x": false, "ftp://github.com/x": false, "file:///x": false, "/x": false,
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := checkURL(u) == nil; got != ok {
			t.Errorf("%s: %v", address, got)
		}
	}
}
