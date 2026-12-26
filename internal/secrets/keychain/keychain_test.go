package keychain

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// fakeTool behaves as the security tool does, with one keychain. asked counts
// the times macOS would ask the user.
type fakeTool struct {
	items map[string]*fakeItem
	asked int
	deny  bool
	// Reports success, as the tool does, for an add that failed.
	full bool
}

type fakeItem struct {
	secret, comment string
	owner           string
}

var added = regexp.MustCompile(`^add-generic-password -U -s "([^"]*)" -a "([^"]*)" -j "([^"]*)" -w "([^"]*)"\n$`)

func (f *fakeTool) run(_ context.Context, stdin string, args ...string) (string, string, int, error) {
	if slices.Equal(args, []string{"-i"}) {
		m := added.FindStringSubmatch(stdin)
		if m == nil || len(stdin) >= 4096 {
			return "", "usage", 2, nil
		}
		if f.full {
			return "", "security: SecKeychainItemCreateFromContent: no space\n", 0, nil
		}
		key := m[1] + "/" + m[2]
		if old := f.items[key]; old != nil && old.owner != "security" {
			f.asked++
		}
		f.items[key] = &fakeItem{secret: m[4], comment: m[3], owner: "security"}
		return "", "", 0, nil
	}
	if len(args) < 5 || args[1] != "-s" || args[3] != "-a" {
		return "", "usage", 2, nil
	}
	key := args[2] + "/" + args[4]
	item := f.items[key]
	if item == nil {
		return "", "security: SecKeychainSearchCopyNext: The specified item could not be found in the keychain.\n", 44, nil
	}
	switch {
	case args[0] == "delete-generic-password":
		delete(f.items, key)
		return "password has been deleted.\n", "", 0, nil
	case args[0] != "find-generic-password":
		return "", "usage", 2, nil
	}
	stdout := "keychain: \"/Users/u/Library/Keychains/login.keychain-db\"\nclass: \"genp\"\nattributes:\n"
	if item.comment == "" {
		stdout += "    \"icmt\"<blob>=<NULL>\n"
	} else {
		stdout += fmt.Sprintf("    \"icmt\"<blob>=%q\n", item.comment)
	}
	if !slices.Contains(args, "-g") {
		return stdout, "", 0, nil
	}
	if item.owner != "security" {
		f.asked++
		if f.deny {
			return "", "security: SecKeychainItemCopyContent: User canceled the operation.\n", 128, nil
		}
	}
	return stdout, "password: " + shown(item.secret) + "\n", 0, nil
}

// shown writes a secret as `security -g` does.
func shown(s string) string {
	if s == "" {
		return ""
	}
	var text strings.Builder
	odd := false
	for _, c := range []byte(s) {
		if c < ' ' || c > '~' {
			odd = true
			fmt.Fprintf(&text, "\\%03o", c)
		} else {
			text.WriteByte(c)
		}
	}
	if odd {
		return "0x" + strings.ToUpper(hex.EncodeToString([]byte(s))) + "  \"" + text.String() + "\""
	}
	return `"` + text.String() + `"`
}

func newFake() (*Keychain, *fakeTool) {
	f := &fakeTool{items: map[string]*fakeItem{}}
	return &Keychain{service: "LowMail", run: f.run}, f
}

var samples = []string{
	"secret", "with space", `quote" and ' and \ `, "ação ✓", "line\nbreak", "\x01parts:a:2:00", "", "0x41", "go-keyring-base64:eA==",
	"go-keyring-encoded:41", `back\slash`, strings.Repeat("é", MaxSecret/2),
}

func TestRoundTrip(t *testing.T) {
	k, f := newFake()
	if _, err := k.Get("id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty keychain: %v", err)
	}
	for _, want := range samples {
		if err := k.Set("id", want); err != nil {
			t.Fatalf("%.20q: %v", want, err)
		}
		if got, err := k.Get("id"); err != nil || got != want {
			t.Fatalf("%.20q: got %.20q, %v", want, got, err)
		}
	}
	if ok, err := k.Has("id"); !ok || err != nil {
		t.Fatalf("has: %v, %v", ok, err)
	}
	if err := k.Delete("id"); err != nil {
		t.Fatal(err)
	}
	if ok, err := k.Has("id"); ok || err != nil {
		t.Fatalf("has after delete: %v, %v", ok, err)
	}
	if err := k.Delete("id"); err != nil {
		t.Fatalf("deleting nothing: %v", err)
	}
	if f.asked != 0 {
		t.Fatalf("the user was asked %d times", f.asked)
	}
}

// Items of the versions up to 0.3.0 hold the secret as it is and belong to the
// app: reading one asks the user, once.
func TestItemsOfTheTauriBuilds(t *testing.T) {
	for _, want := range samples {
		k, f := newFake()
		f.items["LowMail/id"] = &fakeItem{secret: want, owner: "LowMail 0.3.0"}
		if strings.HasPrefix(want, "go-keyring-") {
			continue // the prefix is read as go-keyring's
		}
		if ok, err := k.Has("id"); !ok || err != nil || f.asked != 0 {
			t.Fatalf("has: %v, %v, asked %d times", ok, err, f.asked)
		}
		for range 2 {
			if got, err := k.Get("id"); err != nil || got != want {
				t.Fatalf("%.20q: got %.20q, %v", want, got, err)
			}
		}
		if f.asked != 1 {
			t.Fatalf("the user was asked %d times", f.asked)
		}
	}
}

// Saving a new password over such an item asks nothing.
func TestSetOverAnItemOfTheTauriBuilds(t *testing.T) {
	k, f := newFake()
	f.items["LowMail/id"] = &fakeItem{secret: "old", owner: "LowMail 0.3.0"}
	if err := k.Set("id", "new"); err != nil {
		t.Fatal(err)
	}
	if got, err := k.Get("id"); err != nil || got != "new" || f.asked != 0 {
		t.Fatalf("got %q, %v, asked %d times", got, err, f.asked)
	}
}

func TestRefused(t *testing.T) {
	k, f := newFake()
	f.deny = true
	f.items["LowMail/id"] = &fakeItem{secret: "old", owner: "LowMail 0.3.0"}
	if got, err := k.Get("id"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("got %q, %v", got, err)
	}
	if f.items["LowMail/id"] == nil {
		t.Fatal("the item is gone")
	}
}

func TestSetReportsWhatWasNotKept(t *testing.T) {
	k, f := newFake()
	f.full = true
	if err := k.Set("id", "x"); err == nil || !strings.Contains(err.Error(), "no space") {
		t.Fatalf("got %v", err)
	}
}

func TestRefusesNamesAndSizes(t *testing.T) {
	k, f := newFake()
	for _, account := range []string{"", `a" -w "x`, "a\nb", "é"} {
		if err := k.Set(account, "x"); err == nil {
			t.Errorf("account %q accepted", account)
		}
	}
	f.items["LowMail/id"] = &fakeItem{secret: "old", owner: "LowMail 0.3.0"}
	if err := k.Set("id", strings.Repeat("x", MaxSecret+1)); err == nil || f.items["LowMail/id"] == nil {
		t.Errorf("too long: %v, item %v", err, f.items["LowMail/id"])
	}
}
