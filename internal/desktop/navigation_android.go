package desktop

import "github.com/wailsapp/wails/v3/pkg/application"

// guardNavigation is not for Android: PageClient.java keeps links out of the
// WebView there.
func guardNavigation(*application.WebviewWindow, func(address string)) {}
