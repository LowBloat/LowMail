//go:build darwin || (linux && !android)

package updater

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"

	"github.com/LowBloat/LowMail/internal/appimage"
)

// waitAndRun waits for a process to end, then becomes the command that follows.
// It gives up after 150 seconds: quitting takes up to 127 while a message that
// was held for "undo send" goes out.
const waitAndRun = `pid=$1; shift; n=0
while [ "$n" -lt 1500 ] && kill -0 "$pid" 2>/dev/null; do sleep 0.1; n=$((n+1)); done
exec "$@"`

// restart starts the updated copy once this one has quit. Before that, the new
// one would find LowMail running, hand its arguments over and quit.
func restart(policy Policy) error { return runAfter(os.Getpid(), restartCommand(policy)) }

func runAfter(pid int, command []string) error {
	cmd := exec.Command("/bin/sh", append([]string{"-c", waitAndRun, "sh", strconv.Itoa(pid)}, command...)...)
	// Not the old AppImage's libraries: its mount goes away.
	cmd.Env = appimage.Environ()
	// The mount again, or a folder that keeps a disk busy.
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
