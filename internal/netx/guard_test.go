package netx

import (
	"net/netip"
	"testing"
)

func TestPublicAddresses(t *testing.T) {
	for _, private := range []string{
		"127.0.0.1", "10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254", "100.64.0.1", "100.127.255.255",
		"0.0.0.0", "0.1.2.3", "255.255.255.255", "224.0.0.1", "240.0.0.1", "198.18.0.1", "198.19.0.1", "192.0.0.1",
		"192.0.2.1", "198.51.100.1", "203.0.113.1",
		"::1", "::", "::7f00:1", "fe80::1", "fe80::1%eth0", "febf::1", "fec0::1", "fd00::1", "fc00::1", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:10.0.0.1", "64:ff9b::a00:1", "64:ff9b:1::a00:1", "2002:c0a8:101::1", "2002:7f00:1::",
		"2001:db8::1", "2001::1", "100::1",
	} {
		if IsPublicIP(netip.MustParseAddr(private)) {
			t.Errorf("%s must not be public", private)
		}
	}
	for _, public := range []string{
		"93.184.216.34", "1.1.1.1", "172.32.0.1", "100.128.0.1", "198.20.0.1", "223.255.255.255",
		"2606:4700::1111", "::ffff:93.184.216.34", "64:ff9b::5db8:d822", "2002:5db8:d822::1", "2001:4860:4860::8888",
	} {
		if !IsPublicIP(netip.MustParseAddr(public)) {
			t.Errorf("%s is public", public)
		}
	}
	if IsPublicIP(netip.Addr{}) {
		t.Error("no address is not public")
	}
}

func TestCheckURL(t *testing.T) {
	check := func(g Guard, text string) error {
		t.Helper()
		u, err := ParseURL(text)
		if err != nil {
			t.Fatal(text, err)
		}
		return g.CheckURL(u)
	}
	for text, want := range map[string]error{
		"http://example.com/u":           NotHTTPS,
		"ftp://example.com/u":            NotHTTPS,
		"mailto:a@example.com":           NotHTTPS,
		"https://user:pw@example.com/u":  WithCredentials,
		"https://user@example.com/u":     WithCredentials,
		"https://127.0.0.1/u":            PrivateAddress,
		"https://2130706433/u":           PrivateAddress,
		"https://[::1]:8443/u":           PrivateAddress,
		"https://169.254.169.254/latest": PrivateAddress,
		"https://example.com/u":          nil,
		"https://93.184.216.34:8443/u":   nil,
	} {
		if err := check(Strict, text); err != want {
			t.Errorf("%s: %v, want %v", text, err, want)
		}
	}
	for _, text := range []string{"http://127.0.0.1:1/u", "https://localhost/u"} {
		if err := check(LocalTest, text); err != nil {
			t.Errorf("%s: %v", text, err)
		}
	}
	if err := check(LocalTest, "http://a:b@127.0.0.1/"); err != WithCredentials {
		t.Error(err)
	}
}
