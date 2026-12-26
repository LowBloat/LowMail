package openurl

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// settle is how long an opener may take to fail. xdg-open can stay for as long
// as the browser it started, so one that still runs after this has worked.
var settle = 3 * time.Second

// launch opens target with the first of openers (a program and its first
// arguments) that is installed and accepts it, in the environment environ.
// macOS and Linux use it.
func launch(openers [][]string, environ []string, target string) error {
	var errs []error
	for _, opener := range openers {
		program, err := lookPath(opener[0], environ)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		args := append(append([]string{}, opener[1:]...), target)
		if err = start(program, args, environ); err == nil {
			return nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", opener[0], err))
	}
	return errors.Join(errs...)
}

func start(program string, args, environ []string) error {
	var stderr bytes.Buffer
	cmd := exec.Command(program, args...)
	cmd.Env = environ
	cmd.Stderr = &stderr
	// The browser it leaves running may keep stderr open.
	cmd.WaitDelay = time.Second
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, exec.ErrWaitDelay) {
			return nil
		}
		if text := strings.TrimSpace(stderr.String()); text != "" {
			return fmt.Errorf("%w: %.300s", err, text)
		}
		return err
	case <-time.After(settle):
		return nil
	}
}

// lookPath finds program in the PATH of environ: an AppImage's own PATH names
// tools it carries, which open nothing outside it.
func lookPath(program string, environ []string) (string, error) {
	if filepath.IsAbs(program) {
		return program, nil
	}
	for _, kv := range environ {
		list, ok := strings.CutPrefix(kv, "PATH=")
		if !ok {
			continue
		}
		for _, dir := range filepath.SplitList(list) {
			if !filepath.IsAbs(dir) {
				continue
			}
			if path, err := exec.LookPath(filepath.Join(dir, program)); err == nil {
				return path, nil
			}
		}
	}
	return "", fmt.Errorf("%s: %w", program, exec.ErrNotFound)
}
