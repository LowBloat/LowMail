package secrets

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/danieljoos/wincred"
)

// The user's Credential Manager, under a throwaway service name.
func testService(t *testing.T) string {
	service := fmt.Sprintf("LowMail-test-%08x", rand.Uint32())
	t.Setenv("LOWMAIL_KEYRING_SERVICE", service)
	t.Cleanup(func() {
		all, err := wincred.List()
		if err != nil {
			t.Error(err)
		}
		for _, c := range all {
			if strings.HasSuffix(c.TargetName, "."+service) {
				t.Errorf("left behind: %s", c.TargetName)
				_ = wincred.NewGenericCredential(c.TargetName).Delete()
			}
		}
	})
	return service
}

func TestCredentialManager(t *testing.T) {
	service := testService(t)
	s := Open("")
	defer s.Forget("id")
	for _, want := range []string{"secret", "ação ✓ 😀", "", strings.Repeat("x", 1280), strings.Repeat("😀", 641), strings.Repeat("0.AXYA-long_token", 400), "short again"} {
		if err := s.Set("id", want); err != nil {
			t.Fatalf("%d bytes: %v", len(want), err)
		}
		if got, ok := s.Get("id"); !ok || got != want || !s.Has("id") {
			t.Fatalf("%d bytes: got %d, %v", len(want), len(got), ok)
		}
	}
	// Laid out as Rust's keyring did.
	c, err := wincred.GetGenericCredential("id." + service)
	if err != nil {
		t.Fatal(err)
	}
	if c.UserName != "id" || c.Persist != wincred.PersistEnterprise || string(c.CredentialBlob[:6]) != "s\x00h\x00o\x00" {
		t.Errorf("%+v", c)
	}
	s.Forget("id")
	if v, ok := s.Get("id"); ok || s.Has("id") {
		t.Fatalf("still there: %q", v)
	}
}
