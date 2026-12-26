package updater

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
)

// Manifest is latest.json, as .github/scripts/update_manifest.py writes it.
type Manifest struct {
	Version   string              `json:"version"`
	Notes     string              `json:"notes"`
	PubDate   string              `json:"pub_date"`
	Platforms map[string]Platform `json:"platforms"`
}

// Platform is one downloadable package and its signature (base64 of the
// minisign signature text).
type Platform struct {
	URL       string `json:"url"`
	Signature string `json:"signature"`
}

// manifestLimit bounds the manifest read: it is a few kilobytes.
const manifestLimit = 4 << 20

// fetchManifest downloads and parses the manifest at url.
func fetchManifest(ctx context.Context, client *http.Client, url string) (*Manifest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(request(req, "application/json"))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("manifest request failed: %s", resp.Status)
	}
	var m Manifest
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, manifestLimit), &m); err != nil {
		return nil, fmt.Errorf("invalid update manifest: %w", err)
	}
	m.Version = strings.TrimPrefix(strings.TrimSpace(m.Version), "v")
	if _, ok := parseVersion(m.Version); !ok {
		return nil, errors.New("invalid update manifest: no version")
	}
	return &m, nil
}

// selectPackage returns the package for this copy: the one of the policy's
// target when it has one, otherwise of `{os}-{arch}`, as the Tauri updater does
// for installs without a key of their own.
func (m *Manifest) selectPackage(target string) (Platform, error) {
	keys := []string{target}
	if target == "" {
		keys = defaultTargets(runtime.GOOS, runtime.GOARCH)
	}
	for _, key := range keys {
		if p, ok := m.Platforms[key]; ok && p.URL != "" && p.Signature != "" {
			return p, nil
		}
	}
	return Platform{}, fmt.Errorf("this release has no update for %s", strings.Join(keys, " or "))
}

// defaultTargets are the manifest keys tried when the policy names none.
func defaultTargets(goos, goarch string) []string {
	base := goos + "-" + targetArch(goarch)
	if goos == "windows" {
		return []string{base + "-nsis", base}
	}
	return []string{base}
}

// targetArch names goarch the way Rust (and so the manifest) does.
func targetArch(goarch string) string {
	switch goarch {
	case "amd64":
		return "x86_64"
	case "arm64":
		return "aarch64"
	case "386":
		return "i686"
	case "arm":
		return "armv7"
	}
	return goarch
}
