//go:build linux && !android

package autostart

import (
	"os"
	"path/filepath"

	"github.com/LowBloat/LowMail/internal/appimage"
)

func system() (entry, string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return nil, "", err
	}
	program, err := executable()
	// The executable of an AppImage is in a mount that goes away.
	if image := appimage.File(os.Getenv, program); image != "" {
		program = image
	}
	path := filepath.Join(config, "autostart", name+".desktop")
	return file{path: path, write: desktopEntry, read: readDesktopEntry}, program, err
}
