package autostart

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// The user's own Run key is not touched: the same code works on throwaway keys.
func TestRunKey(t *testing.T) {
	base := fmt.Sprintf(`Software\LowMail-test-%08x`, rand.Uint32())
	k := runKey{registry.CURRENT_USER, base + `\Run`, base + `\Approved`}
	approved, _, err := registry.CreateKey(k.root, k.approved, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer approved.Close()
	t.Cleanup(func() {
		for _, path := range []string{k.run, k.approved, base} {
			if err := registry.DeleteKey(k.root, path); err != nil {
				t.Errorf("removing %s: %v", path, err)
			}
		}
	})
	dir := t.TempDir()
	here := filepath.Join(dir, "Low Mail", "lowmail-desktop.exe")
	if err := os.MkdirAll(filepath.Dir(here), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(here, nil, 0o755); err != nil {
		t.Fatal(err)
	}

	check(t, k, false, "")
	if err := k.disable(); err != nil {
		t.Fatal(err)
	}
	if err := k.enable(here); err != nil {
		t.Fatal(err)
	}
	check(t, k, true, here)

	// Turned off, then on, in the Task Manager.
	for _, c := range []struct {
		state []byte
		on    bool
	}{
		{[]byte{3, 0, 0, 0, 0x10, 0x5b, 0x2c, 0x8d, 1, 0x5a, 0xdc, 1}, false},
		{[]byte{2, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, true},
	} {
		if err := approved.SetBinaryValue(name, c.state); err != nil {
			t.Fatal(err)
		}
		check(t, k, c.on, here)
	}
	// Turned on here, it is on again whatever the Task Manager says.
	if err := approved.SetBinaryValue(name, []byte{3, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1}); err != nil {
		t.Fatal(err)
	}
	if err := k.enable(here); err != nil {
		t.Fatal(err)
	}
	check(t, k, true, here)

	// What 0.3.0 wrote: no quotes, and a copy in Program Files that the new
	// setup removed.
	run, err := registry.OpenKey(k.root, k.run, registry.SET_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	for _, old := range []string{here, filepath.Join(dir, "Program Files", "lowmail-desktop.exe")} {
		if err := run.SetStringValue(name, old+" "+Arg); err != nil {
			t.Fatal(err)
		}
		if on, err := k.enabled(); !on || err != nil {
			t.Fatalf("entry of 0.3.0: %v, %v", on, err)
		}
		if err := refresh(k, here); err != nil {
			t.Fatal(err)
		}
		check(t, k, true, here)
	}
	if err := k.disable(); err != nil {
		t.Fatal(err)
	}
	check(t, k, false, "")
}
