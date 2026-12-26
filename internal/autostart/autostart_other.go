//go:build android || (!windows && !darwin && !linux)

package autostart

func system() (entry, string, error) { return nil, "", errUnsupported }
