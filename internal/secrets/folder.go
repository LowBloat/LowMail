package secrets

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// folder keeps each secret in a file named after its id. Android uses it; the
// empty folder holds nothing and refuses everything.
type folder string

var errNoFolder = errors.New("no folder for the secrets")

func (f folder) path(id string) (string, error) {
	if f == "" {
		return "", errNoFolder
	}
	// Ids are UUIDs with a prefix; anything else never reaches the disk.
	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-"
	if id == "" || strings.Trim(id, allowed) != "" {
		return "", errors.New("not an account id")
	}
	return filepath.Join(string(f), id), nil
}

func (f folder) get(id string) (string, error) {
	path, err := f.path(id)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNotFound
	}
	return string(b), err
}

func (f folder) has(id string) (bool, error) {
	path, err := f.path(id)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// set replaces the file in one step: a crash leaves the old secret or the new.
func (f folder) set(id, secret string) error {
	path, err := f.path(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(string(f), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(string(f), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.WriteString(secret)
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (f folder) remove(id string) error {
	path, err := f.path(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
