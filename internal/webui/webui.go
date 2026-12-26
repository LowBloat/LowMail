// Package webui holds the interface (src/), built by `bun run build` into
// dist/ here, and embedded in both the desktop app and the web server.
package webui

import (
	"embed"
	"encoding/json/v2"
	"io/fs"
	"sync"
)

// The whole folder rather than dist/ alone, so the package also compiles
// before the interface was built.
//
//go:embed all:*
var files embed.FS

// Files is the built interface: index.html, assets/ and the rest of dist/.
func Files() fs.FS {
	dist, err := fs.Sub(files, "dist")
	if err != nil {
		panic(err) // only for an invalid name
	}
	return dist
}

// Built reports whether the interface is in this binary.
func Built() bool {
	_, err := fs.Stat(files, "dist/index.html")
	return err == nil
}

// Version is the version in package.json, which the build of the interface
// writes to dist/version.json; "0.0.0" before it was built.
var Version = sync.OnceValue(func() string {
	b, err := files.ReadFile("dist/version.json")
	if err != nil {
		return "0.0.0"
	}
	var v struct {
		Version string `json:"version"`
	}
	if json.Unmarshal(b, &v) != nil || v.Version == "" {
		return "0.0.0"
	}
	return v.Version
})
