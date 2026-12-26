//go:build !demo

package main

import "errors"

func demo() error {
	return errors.New("this build has no demo mail server; run `go run -tags demo ./cmd/lowmail demo`")
}
