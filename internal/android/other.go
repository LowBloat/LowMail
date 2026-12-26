//go:build !android

package android

import "github.com/LowBloat/LowMail/internal/apperr"

var errElsewhere = apperr.NewInternal("This works only on Android.")

// Start does nothing here.
func Start() error { return nil }

// DataDir fails here.
func DataDir() (string, error) { return "", errElsewhere }

// SaveFile fails here.
func SaveFile(name, mime string, data []byte) (bool, error) { return false, errElsewhere }

// OpenURL fails here.
func OpenURL(address string) error { return errElsewhere }

// Notify fails here.
func Notify(title, body, tag string) error { return errElsewhere }

// NotificationsAllowed fails here.
func NotificationsAllowed() (bool, error) { return false, errElsewhere }

// SetContentSecurityPolicy does nothing here: the asset server's header works.
func SetContentSecurityPolicy(policy string) error { return nil }

// SetBackground does nothing here.
func SetBackground(color string) error { return nil }
