// Command licenses prints the licences of the code that is built into LowMail
// without being in this repository: Go, the Go modules and the npm packages of
// the interface. Every release package carries the result, next to
// THIRD_PARTY_NOTICES.md.
//
//	go run ./tools/licenses > THIRD_PARTY_LICENSES.txt
//
// It runs in the root of the repository and needs node_modules (`bun
// install`). One list serves every package: it has what any of them contains.
// A module or npm package without a licence file is an error, so no release
// leaves one out.
package main

import (
	"cmp"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// The programs of a release and the systems they are built for.
var programs = []struct{ os, cgo, path string }{
	{"windows", "0", "."},
	{"linux", "1", "."},
	{"darwin", "1", "."},
	{"android", "1", "."},
	{"linux", "0", "./cmd/lowmail"},
}

// The build tags of the packaging scripts. Those of one system change nothing
// on another.
const tags = "production,gtk3,sqlite3_flock"

// npm packages published without their licence, and the Go module of the same
// project, which has it.
var licensedByModule = map[string]string{
	"@wailsio/runtime": "github.com/wailsapp/wails/v3",
}

// Published without their licence too, but parts of Svelte's compiler, which
// makes the interface and is not in it.
var notInside = []string{"is-reference", "locate-character"}

var licenseFile = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice)([-_][\w.-]+)?(\.(md|txt))?$`)

// component is a part with a licence of its own.
type component struct {
	name, version, license string
}

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "licenses:", err)
		os.Exit(1)
	}
}

func run(w io.Writer) error {
	modules, err := goModules()
	if err != nil {
		return err
	}
	packages, err := npmPackages(".", modules)
	if err != nil {
		return err
	}
	return write(w, append(modules, packages...))
}

// write prints each licence once, below everything that is under it.
func write(w io.Writer, components []component) error {
	slices.SortFunc(components, func(a, b component) int {
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(a.version, b.version))
	})
	var texts []string
	names := map[string][]string{}
	for _, c := range components {
		if names[c.license] == nil {
			texts = append(texts, c.license)
		}
		names[c.license] = append(names[c.license], c.name+" "+c.version)
	}
	line := strings.Repeat("=", 78)
	var b strings.Builder
	b.WriteString("Licences of the libraries built into LowMail.\n\n" +
		"The desktop app, the Android app and the web server do not all contain every one\n" +
		"of them. THIRD_PARTY_NOTICES.md lists the other work of others in LowMail.\n")
	for _, text := range texts {
		fmt.Fprintf(&b, "\n%s\n%s\n%s\n\n%s\n", line, strings.Join(names[text], "\n"), line, text)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// goModules finds the licences of Go and of every module with a package in one
// of the programs.
func goModules() ([]component, error) {
	out, err := goTool(nil, "env", "GOROOT", "GOVERSION")
	if err != nil {
		return nil, err
	}
	root, version, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(out, "\r\n", "\n")), "\n")
	license, err := licenses(root, root)
	if err != nil {
		return nil, fmt.Errorf("Go: %w", err)
	}
	found := []component{{"Go", strings.TrimPrefix(version, "go"), license}}

	type module struct {
		version, root string
		used          []string // folders of its packages in the programs
	}
	modules := map[string]*module{}
	for _, p := range programs {
		out, err := goTool([]string{"GOOS=" + p.os, "GOARCH=amd64", "CGO_ENABLED=" + p.cgo}, "list", "-deps", "-tags", tags,
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}\t{{$.Dir}}{{end}}{{end}}", p.path)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(out, "\n") {
			f := strings.Split(strings.TrimSpace(line), "\t")
			if len(f) != 4 {
				continue // the standard library, or LowMail
			}
			if modules[f[0]] == nil {
				modules[f[0]] = &module{version: f[1], root: f[2]}
			}
			modules[f[0]].used = append(modules[f[0]].used, f[3])
		}
	}
	for path, m := range modules {
		license, err := licenses(m.root, m.used...)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", path, m.version, err)
		}
		found = append(found, component{path, m.version, license})
	}
	return found, nil
}

func goTool(env []string, args ...string) (string, error) {
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go %s: %w", args[0], err)
	}
	return string(out), nil
}

// npmPackages finds the licences of the packages the interface is made with:
// the dependencies in package.json and Svelte, whose runtime is compiled in,
// with their own dependencies.
func npmPackages(root string, modules []component) ([]component, error) {
	project, err := readPackage(root)
	if err != nil {
		return nil, err
	}
	var found []component
	seen := map[string]bool{}
	var add func(from, name string) error
	add = func(from, name string) error {
		dir, err := npmFolder(root, from, name)
		if err != nil || seen[dir] || slices.Contains(notInside, name) {
			return err
		}
		seen[dir] = true
		p, err := readPackage(dir)
		if err != nil {
			return err
		}
		license, err := licenses(dir, dir)
		if i := slices.IndexFunc(modules, func(m component) bool { return m.name == licensedByModule[name] }); err != nil && i >= 0 {
			license, err = modules[i].license, nil
		}
		if err != nil {
			return fmt.Errorf("%s %s: %w", name, p.Version, err)
		}
		found = append(found, component{name, p.Version, license})
		for name := range p.Dependencies {
			if err := add(dir, name); err != nil {
				return err
			}
		}
		return nil
	}
	for name := range project.Dependencies {
		if err := add(root, name); err != nil {
			return nil, err
		}
	}
	return found, add(root, "svelte")
}

// npmFolder finds a package the way Node does: in the node_modules of the
// package that asks for it, or of a folder above.
func npmFolder(root, from, name string) (string, error) {
	for dir := from; ; dir = filepath.Dir(dir) {
		folder := filepath.Join(dir, "node_modules", filepath.FromSlash(name))
		if _, err := os.Stat(filepath.Join(folder, "package.json")); err == nil {
			return folder, nil
		}
		if dir == root {
			return "", fmt.Errorf("%s is not in node_modules: run `bun install`", name)
		}
	}
}

type npmPackage struct {
	Version      string            `json:"version"`
	Dependencies map[string]string `json:"dependencies"`
}

func readPackage(dir string) (p npmPackage, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

// licenses joins the licence files in root, in dirs below it and in the folders
// between: part of a module may come from elsewhere, under its own licence.
func licenses(root string, dirs ...string) (string, error) {
	folders := []string{root}
	for _, dir := range dirs {
		for ; !slices.Contains(folders, dir) && len(dir) > len(root); dir = filepath.Dir(dir) {
			folders = append(folders, dir)
		}
	}
	var texts []string
	for _, folder := range folders {
		entries, err := os.ReadDir(folder)
		if err != nil {
			return "", err
		}
		for _, e := range entries {
			if e.IsDir() || !licenseFile.MatchString(e.Name()) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(folder, e.Name()))
			if err != nil {
				return "", err
			}
			text := strings.TrimSpace(strings.ReplaceAll(string(b), "\r\n", "\n"))
			if text != "" && !slices.Contains(texts, text) {
				texts = append(texts, text)
			}
		}
	}
	if len(texts) == 0 {
		return "", errors.New("no licence file")
	}
	return strings.Join(texts, "\n\n"), nil
}
