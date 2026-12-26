//go:build darwin || (linux && !android)

package updater

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRunAfterWaitsForTheProcess(t *testing.T) {
	old := exec.Command("sleep", "0.5")
	if err := old.Start(); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "a file")
	if err := runAfter(old.Process.Pid, []string{"/bin/sh", "-c", `echo started > "$1"`, "sh", out}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if fileExists(out) {
		t.Fatal("started while the old process was running")
	}
	_ = old.Wait()
	for range 100 {
		if b, _ := os.ReadFile(out); string(b) == "started\n" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("not started")
}
