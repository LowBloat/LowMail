//go:build linux && !android

package updater

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
)

const installerFormat = ""

// install replaces a writable AppImage, or hands a .deb/.rpm to dpkg/rpm
// through pkexec, which asks for the administrator password.
func install(pkg *verified, policy Policy) error {
	switch policy.Channel {
	case "appimage":
		target, err := filepath.EvalSymlinks(policy.path)
		if err != nil {
			return err
		}
		return replaceFile(target, pkg.path)
	case "deb":
		return pkexec("dpkg", "-i", pkg.path)
	case "rpm":
		return pkexec("rpm", "-U", pkg.path)
	}
	return errCannotInstall
}

func pkexec(program, flag, file string) error {
	out, err := exec.Command("pkexec", program, flag, file).CombinedOutput()
	// Its codes: 126 for a dialog the user closed; 127 when it could not ask
	// (no polkit agent in the session) or the user may not install, which its
	// output tells.
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() == 126 {
		return errors.New("the update needs the administrator password, which was not given")
	}
	if err != nil {
		return fmt.Errorf("%s could not install the update: %w: %s", program, err, out)
	}
	return nil
}

func restartCommand(policy Policy) []string { return []string{policy.path} }
