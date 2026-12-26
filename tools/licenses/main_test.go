package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tree writes files, by path, into a new folder.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestLicensesOfAModule(t *testing.T) {
	root := tree(t, map[string]string{
		"LICENSE":            "module\r\nlicence\n",
		"license.go":         "package x",
		"part/deep/x.go":     "package deep",
		"part/LICENSE.txt":   "licence of the part",
		"unused/LICENSE":     "licence of a part nobody uses",
		"part/deep/NOTICE":   "notice",
		"part/deep/LICENCES": "not the name of a licence",
	})
	got, err := licenses(root, filepath.Join(root, "part", "deep"), root)
	if want := "module\nlicence\n\nnotice\n\nlicence of the part"; err != nil || got != want {
		t.Errorf("%q, %v", got, err)
	}

	bare := tree(t, map[string]string{"x/x.go": "package x", "LICENSE": " \n"})
	if got, err := licenses(bare, filepath.Join(bare, "x")); err == nil {
		t.Errorf("a module without a licence: %q", got)
	}
}

func TestNpmPackages(t *testing.T) {
	files := map[string]string{
		"package.json":                                       `{"dependencies": {"@a/a": "^1", "@wailsio/runtime": "1"}}`,
		"node_modules/@a/a/package.json":                     `{"version": "1.2.3", "dependencies": {"b": "^2"}}`,
		"node_modules/@a/a/LICENSE.md":                       "a",
		"node_modules/@a/a/node_modules/b/package.json":      `{"version": "2.0.0"}`,
		"node_modules/@a/a/node_modules/b/license":           "b2",
		"node_modules/b/package.json":                        `{"version": "1.0.0", "dependencies": {"@a/a": "^1"}}`,
		"node_modules/b/LICENSE":                             "b1",
		"node_modules/svelte/package.json":                   `{"version": "5.0.0", "dependencies": {"b": "^1", "is-reference": "^3"}}`,
		"node_modules/svelte/LICENSE.md":                     "svelte",
		"node_modules/is-reference/package.json":             `{"version": "3.0.0"}`,
		"node_modules/@wailsio/runtime/package.json":         `{"version": "3.2.0"}`,
		"node_modules/only-for-development/package.json":     `{"version": "1.0.0"}`,
		"node_modules/@a/a/node_modules/b/dist/package.json": `{}`,
	}
	wails := component{"github.com/wailsapp/wails/v3", "v3.2.0", "wails"}
	found, err := npmPackages(tree(t, files), []component{wails})
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := write(&b, append(found, wails)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\n@a/a 1.2.3\n", "\nb 1.0.0\n", "\nb 2.0.0\n", "\nsvelte 5.0.0\n",
		"\n@wailsio/runtime 3.2.0\ngithub.com/wailsapp/wails/v3 v3.2.0\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in:\n%s", want, b.String())
		}
	}
	if len(found) != 5 {
		t.Errorf("%d packages: %v", len(found), found)
	}

	delete(files, "node_modules/@a/a/node_modules/b/license")
	if _, err := npmPackages(tree(t, files), nil); err == nil || !strings.HasPrefix(err.Error(), "b 2.0.0: no licence") {
		// Whichever comes first: the runtime has none either without its module.
		if err == nil || !strings.HasPrefix(err.Error(), "@wailsio/runtime 3.2.0: no licence") {
			t.Errorf("a package without a licence: %v", err)
		}
	}
	delete(files, "node_modules/b/package.json")
	if _, err := npmPackages(tree(t, files), []component{wails}); err == nil {
		t.Error("a package that is not installed is accepted")
	}
}
