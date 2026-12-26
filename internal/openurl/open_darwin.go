package openurl

import "os"

var openers = [][]string{{"/usr/bin/open"}}

func open(address string) error { return launch(openers, os.Environ(), address) }

func openFile(path string) error { return launch(openers, os.Environ(), path) }
