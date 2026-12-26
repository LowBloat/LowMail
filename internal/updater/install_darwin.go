package updater

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const installerFormat = "darwin"

// install unpacks the .app.tar.gz next to the bundle (same volume, so the
// renames work) and swaps it with the bundle in one step where the file
// system can (APFS), or moves the old one aside and restores it on failure.
func install(pkg *verified, policy Policy) error {
	if policy.Channel != "installer" || policy.path == "" {
		return errCannotInstall
	}
	bundle := policy.path
	staging, err := os.MkdirTemp(filepath.Dir(bundle), ".lowmail-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	staged := filepath.Join(staging, "new.app")
	if err := extractAppBundle(pkg.path, staged); err != nil {
		return err
	}
	if err := os.Chmod(staged, 0o755); err != nil {
		return err
	}
	// After a swap, staged holds the old bundle and goes with staging.
	if err := unix.RenamexNp(staged, bundle, unix.RENAME_SWAP); err != nil {
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			return err
		}
		old := filepath.Join(staging, "old.app")
		if err := os.Rename(bundle, old); err != nil {
			return err
		}
		if err := os.Rename(staged, bundle); err != nil {
			_ = os.Rename(old, bundle)
			return err
		}
	}
	// Tells Launch Services and the Dock the bundle changed.
	now := time.Now()
	_ = os.Chtimes(bundle, now, now)
	return nil
}

// movable: a folder goes to another parent only with write access to itself.
func movable(bundle string) bool { return unix.Access(bundle, unix.W_OK) == nil }

func restartCommand(policy Policy) []string { return []string{"/usr/bin/open", "-n", policy.path} }
