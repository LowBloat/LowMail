package address

import "testing"

func TestValidate(t *testing.T) {
	for _, ok := range []string{"a@b.c", "ana.maria+x@example.com.br", "alice@localhost", `"a b"@example.com`, "joão@example.com", "a@münchen.de", "a@[127.0.0.1]", "a@[IPv6:::1]", "a_b@x_y.example"} {
		if err := Validate(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "a", "@b.c", "a@", "a b@c.d", ".a@b.c", "a..b@c.d", "a@b..c", "a@-b.c", "a@b.c\r\nBcc: x@y.z", "a@b c", "<a@b.c>", "a,b@c.d"} {
		if Validate(bad) == nil {
			t.Errorf("%q passed", bad)
		}
	}
}

func TestDomains(t *testing.T) {
	if d, ok := DomainOf("Ana <ana@Mail.Example.COM.>"); !ok || d != "mail.example.com" {
		t.Errorf("got %q", d)
	}
	if _, ok := DomainOf("ana"); ok {
		t.Error("no domain")
	}
	for host, want := range map[string]string{
		"mail.example.com": "example.com", "www.example.com.br": "example.com.br", "example.com": "example.com",
		"a.b.co.uk": "b.co.uk", "localhost": "localhost", "192.168.0.1": "192.168.0.1", "x.de.": "x.de",
	} {
		if got := RegistrableDomain(host); got != want {
			t.Errorf("%s: got %s, want %s", host, got, want)
		}
	}
}
