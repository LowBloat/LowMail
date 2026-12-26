//go:build !unix

package openurl

import "os/exec"

func detach(*exec.Cmd) {}
