package autostart

import (
	"errors"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	runPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	// Where the Task Manager and Settings keep what the user turned off.
	approvedPath = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

func system() (entry, string, error) {
	program, err := executable()
	return runKey{registry.CURRENT_USER, runPath, approvedPath}, program, err
}

// runKey is a value of a Run key.
type runKey struct {
	root          registry.Key
	run, approved string
}

func (k runKey) read(path string, get func(registry.Key) error) (found bool, err error) {
	key, err := registry.OpenKey(k.root, path, registry.QUERY_VALUE)
	if err == nil {
		defer key.Close()
		err = get(key)
	}
	if errors.Is(err, registry.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (k runKey) line() (line string, err error) {
	_, err = k.read(k.run, func(key registry.Key) (err error) {
		line, _, err = key.GetStringValue(name)
		return err
	})
	return line, err
}

func (k runKey) enabled() (bool, error) {
	line, err := k.line()
	if err != nil || line == "" {
		return false, err
	}
	var state []byte
	found, err := k.read(k.approved, func(key registry.Key) (err error) {
		state, _, err = key.GetBinaryValue(name)
		return err
	})
	if err != nil || !found {
		return err == nil, err
	}
	// Twelve bytes, the last eight the time it was turned off.
	return len(state) < 8 || strings.Trim(string(state[len(state)-8:]), "\x00") == "", nil
}

func commandLine(program string) string { return `"` + program + `" ` + Arg }

func (k runKey) command() (string, bool, error) {
	line, err := k.line()
	if err != nil {
		return "", false, err
	}
	// The versions up to 0.3.0 wrote the path without quotes.
	program := strings.Trim(strings.TrimSpace(strings.TrimSuffix(line, Arg)), `"`)
	return program, line == commandLine(program), nil
}

func (k runKey) enable(program string) error {
	key, _, err := registry.CreateKey(k.root, k.run, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	if err := key.SetStringValue(name, commandLine(program)); err != nil {
		return err
	}
	return k.remove(k.approved)
}

func (k runKey) disable() error {
	return errors.Join(k.remove(k.run), k.remove(k.approved))
}

func (k runKey) remove(path string) error {
	key, err := registry.OpenKey(k.root, path, registry.SET_VALUE)
	if err == nil {
		defer key.Close()
		err = key.DeleteValue(name)
	}
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}
