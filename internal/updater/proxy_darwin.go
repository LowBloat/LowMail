package updater

import (
	"context"
	"os/exec"
	"time"

	"golang.org/x/net/http/httpproxy"
)

func systemProxy() httpproxy.Config {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--proxy").Output()
	if err != nil {
		return httpproxy.Config{}
	}
	return macProxy(string(out))
}
