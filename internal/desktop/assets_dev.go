//go:build !production

package desktop

import "os"

// fromDevServer: the interface comes from Vite, through Wails' asset server
// (scripts/dev-app.mjs).
func fromDevServer() bool { return os.Getenv("FRONTEND_DEVSERVER_URL") != "" }
