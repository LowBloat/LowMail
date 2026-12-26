package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// errCannotInstall reports a copy that has no way to install updates.
var errCannotInstall = errors.New("this copy of LowMail cannot install updates: download the new version instead")

// errNoPassword reports that the user closed the dialog that asks for the
// administrator password.
var errNoPassword = errors.New("the update needs the administrator password, which was not given")

// installVerified installs pkg over the copy policy describes. The signature is
// checked again first, so a file changed since the download is never run. On
// Windows it starts the setup, which waits for the app to quit; elsewhere the
// new version is in place on return.
func installVerified(pkg *verified, policy Policy, publicKey string) error {
	if !policy.CanInstall {
		return errCannotInstall
	}
	if err := VerifyFile(pkg.path, pkg.signature, publicKey, pkg.version); err != nil {
		return err
	}
	if err := checkFormat(policy.Channel, pkg.path); err != nil {
		return err
	}
	return install(pkg, policy)
}

// Magic numbers of the packages each channel installs.
var formats = map[string]struct {
	magic []byte
	name  string
}{
	"windows":  {[]byte("MZ"), "a Windows setup program"},
	"darwin":   {[]byte{0x1f, 0x8b}, "a .app.tar.gz archive"},
	"appimage": {[]byte("\x7fELF"), "an AppImage"},
	"deb":      {[]byte("!<arch>\n"), "a .deb package"},
	"rpm":      {[]byte{0xed, 0xab, 0xee, 0xdb}, "an .rpm package"},
}

// checkFormat makes sure the package is what the channel installs.
func checkFormat(channel, file string) error {
	key := channel
	if channel == "installer" {
		key = installerFormat
	}
	f, ok := formats[key]
	if !ok {
		return errCannotInstall
	}
	head := make([]byte, len(f.magic))
	fh, err := os.Open(file)
	if err != nil {
		return err
	}
	defer fh.Close()
	if _, err := io.ReadFull(fh, head); err != nil || !bytes.Equal(head, f.magic) {
		return fmt.Errorf("the update is not %s", f.name)
	}
	return nil
}

// replaceFile puts the content of src at target, keeping target's mode. The
// new file is written next to target and renamed over it, so target is
// never half written (a running AppImage keeps its open inode).
func replaceFile(target, src string) error {
	info, err := os.Stat(target)
	if err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(target), ".lowmail-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	// On disk before the rename, or a power cut could leave an empty app.
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), info.Mode().Perm()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), target)
}

// extractAppBundle unpacks a .app.tar.gz (LowMail.app/...) into dest,
// dropping the first path component as the Tauri updater does, so dest
// becomes the bundle.
func extractAppBundle(archive, dest string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	files := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		rel, ok := bundlePath(h.Name)
		if !ok {
			return fmt.Errorf("unsafe path in update archive: %q", h.Name)
		}
		if rel == "" {
			continue
		}
		out := filepath.Join(dest, filepath.FromSlash(rel))
		mode := os.FileMode(h.Mode).Perm()
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(out, mode|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			w, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode|0o600)
			if err != nil {
				return err
			}
			_, err = io.Copy(w, tr)
			if cerr := w.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			files++
		case tar.TypeSymlink:
			// Frameworks link Versions/Current and the like; the link must
			// stay inside the bundle.
			if path.IsAbs(h.Linkname) {
				return fmt.Errorf("unsafe link in update archive: %q", h.Name)
			}
			if _, ok := bundlePath("x/" + path.Join(path.Dir(rel), h.Linkname)); !ok {
				return fmt.Errorf("unsafe link in update archive: %q", h.Name)
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, out); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported entry in update archive: %q", h.Name)
		}
	}
	if files == 0 {
		return errors.New("the update archive is empty")
	}
	return nil
}

// bundlePath is name without its first component; false when it would
// leave the bundle.
func bundlePath(name string) (string, bool) {
	name = strings.TrimPrefix(name, "./")
	if path.IsAbs(name) || strings.Contains(name, `\`) {
		return "", false
	}
	_, rest, _ := strings.Cut(name, "/")
	clean := path.Clean("/" + rest)
	if clean == "/" {
		return "", true
	}
	for _, part := range strings.Split(rest, "/") {
		if part == ".." {
			return "", false
		}
	}
	return strings.TrimPrefix(clean, "/"), true
}
