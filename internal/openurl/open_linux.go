//go:build linux && !android

package openurl

import (
	"context"
	"errors"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/LowBloat/LowMail/internal/appimage"
)

// What desktops offer to open an address or a file, the common one first.
var openers = [][]string{{"xdg-open"}, {"gio", "open"}, {"kde-open"}, {"kde-open5"}, {"gnome-open"}}

func open(address string) error {
	err := launch(openers, appimage.Environ(), address)
	if err == nil {
		return nil
	}
	// Without xdg-utils the desktop portal still knows the default apps.
	return errors.Join(err, askPortal(address))
}

func openFile(path string) error { return launch(openers, appimage.Environ(), path) }

func askPortal(address string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return err
	}
	defer conn.Close()
	return conn.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop").
		CallWithContext(ctx, "org.freedesktop.portal.OpenURI.OpenURI", 0, "", address, map[string]dbus.Variant{}).Err
}
