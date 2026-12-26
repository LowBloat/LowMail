//go:build android || (!windows && !darwin && !linux)

package updater

const installerFormat = ""

func install(*verified, Policy) error { return errCannotInstall }

func restart(Policy) error { return errCannotInstall }
