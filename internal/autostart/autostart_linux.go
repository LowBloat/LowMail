//go:build linux && !android

package autostart

import (
	"os"
	"path/filepath"
)

func system() (entry, string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return nil, "", err
	}
	// The executable of an AppImage is in a mount that goes away.
	program := os.Getenv("APPIMAGE")
	if program == "" {
		program, err = executable()
	}
	path := filepath.Join(config, "autostart", name+".desktop")
	return file{path: path, write: desktopEntry, read: readDesktopEntry}, program, err
}
