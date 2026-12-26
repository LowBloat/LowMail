// LowMail: an e-mail client for the desktop and Android. The web version is
// cmd/lowmail; both run on the same engine (internal/service).
package main

import (
	_ "embed"
	"log/slog"
	"os"

	"github.com/LowBloat/LowMail/internal/android"
	"github.com/LowBloat/LowMail/internal/desktop"
)

//go:embed packaging/icons/128x128.png
var icon []byte

func main() {
	// Before anything else: on Android this makes the folders, the clock and
	// the log of the system usable. It does nothing elsewhere.
	if err := android.Start(); err != nil {
		slog.Error("Android is not ready", "error", err)
	}
	if err := desktop.Run(icon); err != nil {
		slog.Error("LowMail could not start", "error", err)
		if !desktop.OnAndroid {
			os.Exit(1) // There it would take the activity down with it.
		}
	}
}
