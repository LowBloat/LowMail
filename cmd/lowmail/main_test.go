package main

import (
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/webui"
)

func TestLogLevel(t *testing.T) {
	const off = slog.LevelError + 100
	for filters, want := range map[string]slog.Level{
		"":                         slog.LevelInfo,
		"info":                     slog.LevelInfo,
		"DEBUG":                    slog.LevelDebug,
		"trace":                    slog.LevelDebug,
		" warn ":                   slog.LevelWarn,
		"error":                    slog.LevelError,
		"off":                      off,
		"nonsense":                 slog.LevelInfo,
		"lowmail=debug":            slog.LevelDebug,
		"warn,lowmail_server=info": slog.LevelInfo,
		"lowmail_core=debug,warn":  slog.LevelDebug,
		"warn,hyper=debug":         slog.LevelWarn,
		"hyper=debug":              slog.LevelInfo,
		"error,lowmail=loud":       slog.LevelError,
	} {
		if got := logLevel(filters); got != want {
			t.Errorf("%q: %v, not %v", filters, got, want)
		}
	}
}

// output runs the command and returns what it printed.
func output(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	capture := func(f **os.File) func() string {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		old := *f
		*f = w
		return func() string {
			*f = old
			w.Close()
			text, err := io.ReadAll(r)
			if err != nil {
				t.Fatal(err)
			}
			return string(text)
		}
	}
	defer slog.SetDefault(slog.Default())
	out, errors := capture(&os.Stdout), capture(&os.Stderr)
	code = run(args)
	return code, out(), errors()
}

func TestCommands(t *testing.T) {
	for _, name := range []string{"version", "--version", "-V"} {
		if code, out, _ := output(t, name); code != 0 || out != "lowmail "+webui.Version()+"\n" {
			t.Errorf("%s: %d %q", name, code, out)
		}
	}
	if code, _, text := output(t, "help"); code != 2 || !strings.HasPrefix(text, "usage: lowmail [serve|check|healthcheck|demo|version]\n") {
		t.Errorf("%d %q", code, text)
	}
	t.Setenv("LOWMAIL_LISTEN", "nonsense")
	for _, args := range [][]string{nil, {"serve"}, {"healthcheck"}} {
		if code, _, text := output(t, args...); code != 1 || !strings.HasPrefix(text, "Error: ") {
			t.Errorf("%v: %d %q", args, code, text)
		}
	}
	if code, _, text := output(t, "check", "--send-to"); code != 1 || text != "Error: --send-to needs an address\n" {
		t.Errorf("%d %q", code, text)
	}
	t.Setenv("LOWMAIL_LISTEN", "")
	t.Setenv("LOWMAIL_CHECK_PASSWORD", "x")
	t.Setenv("LOWMAIL_ALLOWED_DOMAINS", "example.com")
	if code, out, _ := output(t, "check", "ana@example.org"); code != 1 || out != "  [FAIL] address: This server does not handle that domain.\n" {
		t.Errorf("%d %q", code, out)
	}
}
