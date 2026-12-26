//go:build !windows && !darwin

package updater

import "golang.org/x/net/http/httpproxy"

// systemProxy: Linux desktops export theirs to the environment.
func systemProxy() httpproxy.Config { return httpproxy.Config{} }
