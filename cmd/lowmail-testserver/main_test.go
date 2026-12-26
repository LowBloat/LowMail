package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/testserver"
)

func TestParseArgs(t *testing.T) {
	config, err := parseArgs(nil)
	if err != nil || config.Bind.String() != "127.0.0.1" || config.IMAPPort != 1143 || config.SMTPPort != 1025 ||
		config.SievePort != 4190 || config.DAVPort != 5232 || !config.SeedDemoData || len(config.Users) != 2 || config.OAuth != nil {
		t.Errorf("got %+v, %v", config, err)
	}
	config, err = parseArgs(strings.Fields("--bind ::1 --imap-port 0 --smtp-port 1 --sieve-port 2 --dav-port 65535 --no-seed --user a@x:b:c --user d@x:"))
	if err != nil || config.Bind.String() != "::1" || config.IMAPPort != 0 || config.SMTPPort != 1 ||
		config.SievePort != 2 || config.DAVPort != 65535 || config.SeedDemoData ||
		!slices.Equal(config.Users, []testserver.User{{Email: "a@x", Password: "b:c"}, {Email: "d@x"}}) {
		t.Errorf("got %+v, %v", config, err)
	}
	for _, args := range []string{"--foo", "foo", "--no-seed foo", "--bind", "--bind localhost", "--imap-port 65536", "--dav-port x", "--user a@x"} {
		if _, err := parseArgs(strings.Fields(args)); err == nil || errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: %v", args, err)
		}
	}
	for _, args := range []string{"-h", "--no-seed --help"} {
		if _, err := parseArgs(strings.Fields(args)); !errors.Is(err, flag.ErrHelp) {
			t.Errorf("%s: %v", args, err)
		}
	}
}

func TestRun(t *testing.T) {
	const ports = "--imap-port 0 --smtp-port 0 --sieve-port 0 --dav-port 0"
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	read, write := io.Pipe()
	ended := make(chan error, 1)
	go func() {
		err := run(ctx, strings.Fields(ports), write)
		_ = write.Close()
		ended <- err
	}()

	var out strings.Builder
	buf := make([]byte, 256)
	for !strings.Contains(out.String(), "Press Ctrl+C") {
		n, err := read.Read(buf)
		if err != nil {
			t.Fatal(out.String(), err)
		}
		out.Write(buf[:n])
	}
	want := regexp.MustCompile(`^LowMail test server \(plain TCP, no TLS\)
  IMAP        (127\.0\.0\.1:\d+)
  SMTP        127\.0\.0\.1:\d+
  ManageSieve 127\.0\.0\.1:\d+
  CalDAV      http://127\.0\.0\.1:\d+/
Accounts \(login = full email address\):
  alice@lowmail\.test / alice
  bob@lowmail\.test / bob
Demo data seeded for alice@lowmail\.test
Press Ctrl\+C to stop\.
$`)
	found := want.FindStringSubmatch(out.String())
	if found == nil {
		t.Fatalf("got %s", out.String())
	}
	conn, err := net.Dial("tcp", found[1])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	stop()
	if rest, err := io.ReadAll(read); err != nil || string(rest) != "Shutting down...\n" {
		t.Errorf("at the end %q, %v", rest, err)
	}
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if _, err := net.Dial("tcp", found[1]); err == nil {
		t.Error("the server still answers")
	}
}

func TestRunWithoutServer(t *testing.T) {
	var out strings.Builder
	if err := run(t.Context(), []string{"--help"}, &out); err != nil || out.String() != usage+"\n" {
		t.Errorf("got %q, %v", out.String(), err)
	}
	out.Reset()
	if err := run(t.Context(), []string{"--foo"}, &out); err == nil || !strings.HasSuffix(err.Error(), "\n\n"+usage) || out.Len() > 0 {
		t.Errorf("got %q, %v", out.String(), err)
	}
}

func TestLogLevel(t *testing.T) {
	for filter, want := range map[string]slog.Level{
		"": slog.LevelInfo, "debug": slog.LevelDebug, "trace": slog.LevelDebug, "warn": slog.LevelWarn, "ERROR": slog.LevelError,
		"lowmail_testserver=debug": slog.LevelDebug, "nonsense": slog.LevelInfo,
	} {
		if got := logLevel(filter); got != want {
			t.Errorf("%q: %s", filter, got)
		}
	}
}
