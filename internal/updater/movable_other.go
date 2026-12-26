//go:build !darwin

package updater

func movable(string) bool { return false }
