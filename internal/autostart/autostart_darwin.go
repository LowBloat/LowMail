package autostart

import (
	"os"
	"path/filepath"
)

func system() (entry, string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, "", err
	}
	program, err := executable()
	path := filepath.Join(home, "Library", "LaunchAgents", name+".plist")
	return file{path: path, write: launchAgent, read: readLaunchAgent}, program, err
}
