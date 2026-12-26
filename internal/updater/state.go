package updater

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
)

const (
	// A check that hangs (a network that changed under it, a sleeping
	// laptop) would otherwise keep every later check waiting.
	checkTimeout = 30 * time.Second
	// A download stops when nothing arrives for this long, or when it has
	// not finished after the second limit, long enough for the largest package
	// (100 MB) on a line of 64 kbit/s.
	stallTimeout    = 60 * time.Second
	downloadTimeout = 6 * time.Hour
)

// Codes of the errors the interface has its own text for.
const (
	codeCheck     = "updateCheck"
	codeDownload  = "updateDownload"
	codeInstall   = "updateInstall"
	codeCancelled = "updateCancelled"
	codeRestart   = "updateRestart"
)

// ProgressEvent is emitted with a Progress while a package is downloaded.
const ProgressEvent = "update-progress"

// Progress is the payload of ProgressEvent. Total is null when the server does
// not send the size.
type Progress struct {
	Version  string `json:"version"`
	Received int64  `json:"received"`
	Total    *int64 `json:"total"`
}

// Release is a version newer than this one, with its notes in Markdown.
type Release struct {
	Version string `json:"version"`
	Notes   string `json:"notes"`
}

// Updater holds the self-update state of the app: the manifest of the last
// check, the running download and the verified package.
type Updater struct {
	current string
	emit    func(Progress)
	quit    func()

	// Where updates come from, the key they are checked with and where they
	// are kept; tests use a local server and a throwaway key.
	manifestURL string
	publicKey   string
	client      *http.Client
	folder      func() (string, error)
	policy      func() Policy
	install     func(*verified, Policy, string) error
	restart     func(Policy) error

	mu         sync.Mutex
	manifest   *Manifest
	job        *job
	ready      *verified
	installing bool
	closed     bool
}

// job is a running download. pkg and err are set before done is closed.
type job struct {
	version string
	cancel  context.CancelFunc
	stopped bool // Cancel was called
	done    chan struct{}
	pkg     *verified
	err     error
}

// New returns the Updater of a copy of version current. emit sends
// ProgressEvent to the interface. quit ends the app once an update is
// installed; it is called on a goroutine of its own.
func New(current string, emit func(Progress), quit func()) *Updater {
	return &Updater{
		current:     current,
		emit:        emit,
		quit:        quit,
		manifestURL: ManifestURL,
		publicKey:   PublicKey,
		client:      newClient(),
		folder:      downloadFolder,
		policy:      sync.OnceValue(detectPolicy),
		install:     installVerified,
		restart:     restart,
	}
}

// Policy says whether this copy can update itself.
func (u *Updater) Policy() Policy { return u.policy() }

// Check returns the latest release if it is newer than this copy, else nil.
func (u *Updater) Check(ctx context.Context) (*Release, error) {
	m, err := u.fetchManifest(ctx)
	if err != nil {
		return nil, apperr.New(apperr.Network, "Could not check for updates.").WithDetail(err.Error()).WithCode(codeCheck)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.manifest = m
	if newer(m.Version, u.current) {
		return &Release{Version: m.Version, Notes: m.Notes}, nil
	}
	if u.job == nil && u.ready == nil {
		// What the update to this version left. The setup may still run.
		if dir, err := u.folder(); err == nil {
			_ = os.RemoveAll(dir)
		}
	}
	return nil, nil
}

func (u *Updater) fetchManifest(ctx context.Context) (*Manifest, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return fetchManifest(ctx, u.client, u.manifestURL)
}

// Download fetches and verifies the update to version, or to a newer one if a
// release came out since the check. A call for the version already being
// downloaded waits for that download; a call for another version cancels it.
func (u *Updater) Download(ctx context.Context, version string) (*Release, error) {
	policy := u.policy()
	if !policy.CanInstall {
		return nil, cannotInstall()
	}
	version = strings.TrimPrefix(version, "v")

	u.mu.Lock()
	if u.closed {
		u.mu.Unlock()
		return nil, cancelled()
	}
	if r := u.ready; r != nil && r.version == version && fileExists(r.path) {
		u.mu.Unlock()
		return &Release{Version: r.version, Notes: r.notes}, nil
	}
	j := u.job
	if j == nil || j.version != version || j.stopped {
		if j != nil {
			j.cancel()
		}
		j = u.start(version, policy)
	}
	u.mu.Unlock()

	select {
	case <-j.done:
	case <-ctx.Done():
		return nil, cancelled()
	}
	if j.err != nil {
		return nil, j.err
	}
	return &Release{Version: j.pkg.version, Notes: j.pkg.notes}, nil
}

// start runs a download in the background: it goes on when the call that asked
// for it ends. Called with u.mu held.
func (u *Updater) start(version string, policy Policy) *job {
	ctx, cancel := context.WithTimeout(context.Background(), downloadTimeout)
	previous := u.job
	j := &job{version: version, cancel: cancel, done: make(chan struct{})}
	u.job = j
	manifest := u.manifest
	go func() {
		defer cancel()
		if previous != nil {
			// It may be writing the same file.
			<-previous.done
		}
		pkg, err := u.download(ctx, manifest, version, policy)
		if err != nil {
			j.err = downloadError(err)
		} else {
			j.pkg = pkg
		}
		u.mu.Lock()
		if u.job == j {
			u.job = nil
			if err == nil {
				u.ready = pkg
			}
		}
		u.mu.Unlock()
		close(j.done)
	}()
	return j
}

func (u *Updater) download(ctx context.Context, m *Manifest, version string, policy Policy) (*verified, error) {
	if m == nil || m.Version != version {
		var err error
		if m, err = u.fetchManifest(ctx); err != nil {
			return nil, err
		}
	}
	if !newer(m.Version, u.current) {
		return nil, apperr.NewNotFound("LowMail is up to date.")
	}
	root, err := u.folder()
	if err != nil {
		return nil, err
	}
	removeOthers(root, m.Version)
	target := ""
	if policy.Target != nil {
		target = *policy.Target
	}
	return download{
		client:    u.client,
		manifest:  m,
		target:    target,
		dir:       filepath.Join(root, m.Version),
		publicKey: u.publicKey,
		stall:     stallTimeout,
		progress: func(received, total int64) {
			p := Progress{Version: m.Version, Received: received}
			if total > 0 {
				p.Total = &total
			}
			u.emit(p)
		},
	}.run(ctx)
}

// Cancel stops a running download.
func (u *Updater) Cancel() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.job != nil {
		u.job.stopped = true
		u.job.cancel()
	}
}

// Close stops a running download and refuses new ones: the app is quitting.
func (u *Updater) Close() {
	u.mu.Lock()
	u.closed = true
	j := u.job
	u.mu.Unlock()
	if j != nil {
		j.cancel()
		<-j.done
	}
}

// Install installs the downloaded update, starts the new version and quits
// this one. While the update is still being downloaded, or when its file is
// gone (a cleaned temporary folder), it downloads it first.
func (u *Updater) Install(ctx context.Context) error {
	policy := u.policy()
	if !policy.CanInstall {
		return cannotInstall()
	}
	u.mu.Lock()
	if u.installing {
		u.mu.Unlock()
		return apperr.NewInvalid("The update is being installed.")
	}
	u.installing = true
	j, pkg := u.job, u.ready
	u.mu.Unlock()
	done := false
	defer func() {
		if !done {
			u.mu.Lock()
			u.installing = false
			u.mu.Unlock()
		}
	}()

	version := ""
	switch {
	case j != nil:
		version = j.version
	case pkg != nil && !fileExists(pkg.path):
		version = pkg.version
	}
	if version != "" {
		if _, err := u.Download(ctx, version); err != nil {
			return err
		}
		u.mu.Lock()
		pkg = u.ready
		u.mu.Unlock()
	}
	if pkg == nil {
		return apperr.NewInvalid("Download the update first.")
	}
	if err := u.install(pkg, policy, u.publicKey); errors.Is(err, errNoPassword) {
		return apperr.NewInvalid(capitalized(err)).WithCode(codeCancelled)
	} else if err != nil {
		return apperr.NewInternal("Could not install the update.").WithDetail(err.Error()).WithCode(codeInstall)
	}
	if err := u.restart(policy); err != nil {
		return apperr.NewInternal("LowMail " + pkg.version + " is installed. Restart LowMail to use it.").WithDetail(err.Error()).WithCode(codeRestart)
	}
	done = true
	// After the reply, so the interface is not left waiting for one.
	go u.quit()
	return nil
}

func cannotInstall() error { return apperr.NewUnsupported(capitalized(errCannotInstall)) }

func cancelled() error {
	return apperr.New(apperr.Network, "The download was cancelled.").WithCode(codeCancelled)
}

func downloadError(err error) error {
	if errors.Is(err, context.Canceled) {
		return cancelled()
	}
	if e, ok := errors.AsType[*apperr.Error](err); ok {
		return e
	}
	return apperr.New(apperr.Network, "Could not download the update.").WithDetail(err.Error()).WithCode(codeDownload)
}

func capitalized(err error) string {
	s := err.Error()
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// downloadFolder is where packages are kept until they are installed: a folder
// of this user alone, since what is verified in it may be installed with the
// administrator's password.
func downloadFolder() (string, error) {
	if runtime.GOOS == "windows" {
		// The temporary folder is the user's; the cache folder would be
		// %LOCALAPPDATA%\LowMail, where the setup installs.
		return filepath.Join(os.TempDir(), "LowMail-update"), nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "dev.lowbloat.lowmail", "update"), nil
}

// removeOthers deletes the packages of versions other than keep.
func removeOthers(root, keep string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() != keep {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}
