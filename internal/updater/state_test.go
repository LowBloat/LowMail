package updater

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

// newTestUpdater is an installed copy of version current that finds its
// updates on rs. What it installs and whether it quits is sent to events.
func newTestUpdater(t *testing.T, rs *releaseServer, current string) (u *Updater, events chan string) {
	t.Helper()
	events = make(chan string, 10)
	root := filepath.Join(t.TempDir(), "update")
	u = New(current, func(Progress) {}, func() { events <- "quit" })
	u.manifestURL = rs.URL + "/latest.json"
	u.publicKey = readTestdata(t, "throwaway-public.txt")
	u.folder = func() (string, error) { return root, nil }
	u.policy = func() Policy {
		return Policy{Channel: "installer", CanInstall: true, Target: new("windows-x86_64")}
	}
	u.install = func(pkg *verified, policy Policy, key string) error {
		if err := VerifyFile(pkg.path, pkg.signature, key, pkg.version); err != nil {
			return err
		}
		events <- "install " + pkg.version
		return nil
	}
	u.restart = func(Policy) error { events <- "restart"; return nil }
	t.Cleanup(u.Close)
	return u, events
}

func expect(t *testing.T, events <-chan string, want ...string) {
	t.Helper()
	for _, w := range want {
		select {
		case got := <-events:
			if got != w {
				t.Fatalf("got %q, want %q", got, w)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %q", w)
		}
	}
	select {
	case got := <-events:
		t.Fatalf("unexpected %q", got)
	default:
	}
}

func code(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e.Code
	}
	return ""
}

func TestUpdate(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	u, events := newTestUpdater(t, rs, "1.9.0")
	var last Progress
	u.emit = func(p Progress) { last = p }

	r, err := u.Check(t.Context())
	if err != nil || r == nil || *r != (Release{Version: "2.0.0", Notes: "notes"}) {
		t.Fatalf("check: %+v, %v", r, err)
	}
	if err := u.Install(t.Context()); !apperr.Is(err, apperr.Invalid) {
		t.Fatalf("install before the download: %v", err)
	}
	if r, err = u.Download(t.Context(), "2.0.0"); err != nil || r.Version != "2.0.0" {
		t.Fatalf("download: %+v, %v", r, err)
	}
	if last.Version != "2.0.0" || last.Total == nil || last.Received != *last.Total || last.Received != int64(len(rs.asset)) {
		t.Fatalf("progress %+v", last)
	}
	// Asked again, it is there.
	if _, err := u.Download(t.Context(), "v2.0.0"); err != nil || rs.fetched() != 1 {
		t.Fatalf("again: %v, %d requests", err, rs.fetched())
	}
	if err := u.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, events, "install 2.0.0", "restart", "quit")
}

func TestNoUpdate(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	for _, current := range []string{"2.0.0", "2.1.0"} {
		u, _ := newTestUpdater(t, rs, current)
		// The package this version was installed from.
		root, _ := u.folder()
		if err := os.MkdirAll(filepath.Join(root, "2.0.0"), 0o700); err != nil {
			t.Fatal(err)
		}
		if r, err := u.Check(t.Context()); r != nil || err != nil {
			t.Fatalf("%s: %+v, %v", current, r, err)
		}
		if _, err := os.Stat(root); err == nil {
			t.Errorf("%s: old package kept", current)
		}
		if _, err := u.Download(t.Context(), "2.0.0"); !apperr.Is(err, apperr.NotFound) {
			t.Errorf("%s: downloaded: %v", current, err)
		}
	}
}

func TestCheckFails(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	u, _ := newTestUpdater(t, rs, "1.0.0")
	u.manifestURL = rs.URL + "/none"
	if _, err := u.Check(t.Context()); !apperr.Is(err, apperr.Network) || code(err) != codeCheck {
		t.Fatalf("got %v", err)
	}
}

func TestCopiesThatCannotInstall(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	u, _ := newTestUpdater(t, rs, "1.0.0")
	u.policy = func() Policy { return Policy{Channel: "portable"} }
	// They still learn that there is a new version.
	if r, err := u.Check(t.Context()); err != nil || r == nil {
		t.Fatalf("check: %+v, %v", r, err)
	}
	if _, err := u.Download(t.Context(), "2.0.0"); !apperr.Is(err, apperr.Unsupported) {
		t.Errorf("download: %v", err)
	}
	if err := u.Install(t.Context()); !apperr.Is(err, apperr.Unsupported) {
		t.Errorf("install: %v", err)
	}
}

func TestCancelThenDownloadAgain(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	stall := make(chan struct{})
	rs.stall = stall
	u, _ := newTestUpdater(t, rs, "1.0.0")
	started := make(chan struct{}, 100)
	u.emit = func(p Progress) { started <- struct{}{} }
	result := make(chan error, 1)
	go func() { _, err := u.Download(t.Context(), "2.0.0"); result <- err }()
	<-started
	u.Cancel()
	if err := <-result; code(err) != codeCancelled {
		t.Fatalf("got %v", err)
	}
	rs.mu.Lock()
	rs.stall = nil
	rs.mu.Unlock()
	if _, err := u.Download(t.Context(), "2.0.0"); err != nil {
		t.Fatalf("again: %v", err)
	}
}

// The call that asked for a download can go away (a reloaded page); the
// download goes on, and the next call finds it.
func TestDownloadOutlivesItsCall(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	stall := make(chan struct{})
	rs.stall = stall
	u, events := newTestUpdater(t, rs, "1.0.0")
	started := make(chan struct{}, 100)
	u.emit = func(p Progress) { started <- struct{}{} }
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() { _, err := u.Download(ctx, "2.0.0"); result <- err }()
	<-started
	cancel()
	if err := <-result; code(err) != codeCancelled {
		t.Fatalf("got %v", err)
	}
	// Install waits for it.
	go func() { result <- u.Install(t.Context()) }()
	select {
	case err := <-result:
		t.Fatalf("installed without a package: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(stall)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	expect(t, events, "install 2.0.0", "restart", "quit")
	if rs.fetched() != 1 {
		t.Fatalf("%d requests", rs.fetched())
	}
}

func TestInstallDownloadsALostPackageAgain(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	u, events := newTestUpdater(t, rs, "1.0.0")
	if _, err := u.Download(t.Context(), "2.0.0"); err != nil {
		t.Fatal(err)
	}
	root, _ := u.folder()
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := u.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, events, "install 2.0.0", "restart", "quit")
}

func TestInstallFails(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	u, events := newTestUpdater(t, rs, "1.0.0")
	if _, err := u.Download(t.Context(), "2.0.0"); err != nil {
		t.Fatal(err)
	}
	works := u.install
	u.install = func(*verified, Policy, string) error { return errors.New("no password") }
	err := u.Install(t.Context())
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != codeInstall || e.Detail != "no password" {
		t.Fatalf("got %#v", err)
	}
	// Not a failure that a download by hand would solve.
	u.install = func(*verified, Policy, string) error { return errNoPassword }
	if err := u.Install(t.Context()); !apperr.Is(err, apperr.Invalid) || code(err) != codeCancelled {
		t.Fatalf("password dialog closed: %v", err)
	}
	// It stays open and can try again.
	expect(t, events)
	u.install = works
	if err := u.Install(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, events, "install 2.0.0", "restart", "quit")
}

// While the password dialog is open the user can ask again.
func TestInstallRunsOnce(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	u, events := newTestUpdater(t, rs, "1.0.0")
	if _, err := u.Download(t.Context(), "2.0.0"); err != nil {
		t.Fatal(err)
	}
	asked, answer := make(chan struct{}), make(chan struct{})
	works := u.install
	u.install = func(pkg *verified, policy Policy, key string) error {
		close(asked) // Panics the second time.
		<-answer
		return works(pkg, policy, key)
	}
	result := make(chan error, 1)
	go func() { result <- u.Install(t.Context()) }()
	<-asked
	if err := u.Install(t.Context()); !apperr.Is(err, apperr.Invalid) {
		t.Errorf("second install: %v", err)
	}
	close(answer)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	expect(t, events, "install 2.0.0", "restart", "quit")
}

func TestCloseStopsTheDownload(t *testing.T) {
	rs := newReleaseServer(t, "2.0.0")
	rs.stall = make(chan struct{})
	defer close(rs.stall)
	u, _ := newTestUpdater(t, rs, "1.0.0")
	started := make(chan struct{}, 100)
	u.emit = func(p Progress) { started <- struct{}{} }
	result := make(chan error, 1)
	go func() { _, err := u.Download(t.Context(), "2.0.0"); result <- err }()
	<-started
	u.Close()
	if err := <-result; code(err) != codeCancelled {
		t.Fatalf("got %v", err)
	}
	if _, err := u.Download(t.Context(), "2.0.0"); code(err) != codeCancelled {
		t.Fatalf("after Close: %v", err)
	}
}
