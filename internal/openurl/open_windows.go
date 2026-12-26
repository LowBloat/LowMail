package openurl

import (
	"errors"

	"github.com/LowBloat/LowMail/internal/winshell"
)

// open: for a scheme without an app (sms: on most computers) Windows itself
// tells the user so and reports no error.
func open(address string) error { return winshell.Execute("", address, "") }

// openFile lets the user choose an app when none is set for the file.
func openFile(path string) error {
	err := winshell.Execute("", path, "")
	if errors.Is(err, winshell.ErrNoApp) {
		return winshell.Execute("openas", path, "")
	}
	return err
}
