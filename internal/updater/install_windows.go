package updater

import (
	"fmt"

	"github.com/LowBloat/LowMail/internal/winshell"
)

const installerFormat = "windows"

// setupArgs are what the Tauri updater passes the NSIS setup: show the progress
// only (/P), update the existing install (/UPDATE), start the app when done
// (/R).
const setupArgs = "/P /UPDATE /R"

// install starts the setup through the shell, so one that needs elevation gets
// its prompt. The setup waits for this copy to quit.
func install(pkg *verified, policy Policy) error {
	if policy.Channel != "installer" {
		return errCannotInstall
	}
	if err := winshell.Execute("", pkg.path, setupArgs); err != nil {
		return fmt.Errorf("could not start the setup: %w", err)
	}
	return nil
}

// restart: the setup starts the new version itself.
func restart(Policy) error { return nil }
