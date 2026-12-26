//go:build unix

package openurl

import (
	"os/exec"
	"syscall"
)

// detach keeps the browser running when LowMail's session ends.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
