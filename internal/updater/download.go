package updater

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// maxPackage bounds a download, so a broken server cannot fill the disk.
// Packages are under 100 MB.
const maxPackage = 1 << 30

// progressEvery is the least time between two progress reports.
const progressEvery = 100 * time.Millisecond

// errStalled reports a download that stopped receiving data.
var errStalled = errors.New("the download stalled")

// verified is a downloaded package whose signature has been checked.
type verified struct {
	version string
	notes   string
	// path is the downloaded file, named like the release asset.
	path      string
	signature string
}

// download is one package to fetch.
type download struct {
	client   *http.Client
	manifest *Manifest
	// target is the manifest key; empty picks defaultTargets.
	target string
	// dir receives the package; it is created when missing.
	dir       string
	publicKey string
	// stall aborts a download that receives nothing for this long.
	stall time.Duration
	// progress hears of the bytes received so far and in all, 0 when the
	// server does not say.
	progress func(received, total int64)
}

// run fetches the package into dir and verifies its signature. A package that
// fails verification is deleted.
func (d download) run(ctx context.Context) (*verified, error) {
	m := d.manifest
	platform, err := m.selectPackage(d.target)
	if err != nil {
		return nil, err
	}
	name, err := assetName(platform.URL)
	if err != nil {
		return nil, err
	}
	// Private: what is verified here is what the administrator's password
	// installs later.
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return nil, err
	}
	pkg := &verified{version: m.Version, notes: m.Notes, path: filepath.Join(d.dir, name), signature: platform.Signature}

	// Downloaded before, by a copy that quit since: kept if it still verifies.
	if _, err := os.Stat(pkg.path); err == nil {
		if VerifyFile(pkg.path, platform.Signature, d.publicKey, m.Version) == nil {
			return pkg, nil
		}
		_ = os.Remove(pkg.path)
	}

	part := pkg.path + ".part"
	err = d.fetch(ctx, platform.URL, part)
	if err == nil {
		err = VerifyFile(part, platform.Signature, d.publicKey, m.Version)
	}
	if err == nil {
		err = os.Rename(part, pkg.path)
	}
	if err != nil {
		_ = os.Remove(part)
		return nil, err
	}
	return pkg, nil
}

// assetName is the file name of the release asset at address.
func assetName(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", fmt.Errorf("invalid update URL %q", address)
	}
	if err := checkURL(u); err != nil {
		return "", err
	}
	name := path.Base(u.Path)
	if name == "." || name == "/" || name == ".." || strings.ContainsAny(name, `\:*?"<>|`) {
		return "", fmt.Errorf("invalid update URL %q", address)
	}
	return name, nil
}

func (d download) fetch(ctx context.Context, address, dest string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	// The watchdog runs from the request on and restarts with every read.
	watchdog := time.AfterFunc(d.stall, func() { cancel(errStalled) })
	defer watchdog.Stop()
	fail := func(err error) error {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return err
	}

	resp, err := d.client.Do(request(req, "application/octet-stream"))
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download failed: %s", resp.Status)
	}
	total := max(resp.ContentLength, 0)
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	var received int64
	var reported time.Time
	d.progress(0, total)
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			watchdog.Reset(d.stall)
			if received += int64(n); received > maxPackage {
				return errors.New("the update is too large")
			}
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			if time.Since(reported) >= progressEvery {
				reported = time.Now()
				d.progress(received, total)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fail(rerr)
		}
	}
	if total > 0 && received != total {
		return fmt.Errorf("download incomplete: %d of %d bytes", received, total)
	}
	d.progress(received, total)
	return f.Close()
}
