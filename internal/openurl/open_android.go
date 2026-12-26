package openurl

import (
	"errors"

	"github.com/LowBloat/LowMail/internal/android"
)

// open asks Android for the app of this kind of address.
func open(address string) error { return android.OpenURL(address) }

// openFile: other apps cannot read LowMail's private folder, so attachments
// are saved or shared instead.
func openFile(string) error { return errors.New("files are not opened from the app on Android") }
