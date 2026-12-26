// Command lowmail is the LowMail webmail server.
//
//	lowmail serve        run the server (default)
//	lowmail check        test an account against the configured servers
//	lowmail healthcheck  exit 0 when the local server answers
//	lowmail demo         run with a built-in test mail server (needs the build tag demo)
//	lowmail version
package main

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	_ "time/tzdata" // the image has no database for TZ

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/server"
	"github.com/LowBloat/LowMail/internal/webui"
	"golang.org/x/term"
)

const usage = `usage: lowmail [serve|check|healthcheck|demo|version]
  lowmail check <address> [--send-to <address>]   test an account against the configured servers
Settings come from LOWMAIL_* environment variables (see README).
`

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel(os.Getenv("LOWMAIL_LOG"))})))
	netx.UserAgent = "LowMail/" + webui.Version()

	command := "serve"
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	var err error
	switch command {
	case "serve":
		err = serve()
	case "demo":
		err = demo()
	case "check":
		var ok bool
		if ok, err = check(args); err == nil && !ok {
			return 1
		}
	case "healthcheck":
		err = server.Healthcheck(context.Background(), cmp.Or(strings.TrimSpace(os.Getenv("LOWMAIL_LISTEN")), "127.0.0.1:8480"))
	case "version", "--version", "-V":
		fmt.Println("lowmail", webui.Version())
	default:
		fmt.Fprint(os.Stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		if e, ok := errors.AsType[*apperr.Error](err); ok && e.Detail != "" {
			fmt.Fprintln(os.Stderr, " ", e.Detail)
		}
		return 1
	}
	return 0
}

// serve runs the server until Ctrl+C or SIGTERM.
func serve() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second signal ends the process at once.
	context.AfterFunc(ctx, stop)
	config, err := server.ConfigFromEnv()
	if err != nil {
		return err
	}
	providers, err := server.OAuthFromEnv()
	if err != nil {
		return err
	}
	return server.Serve(ctx, config, providers)
}

// check is `lowmail check <address> [--send-to <address>]`. The password
// comes from LOWMAIL_CHECK_PASSWORD or is asked without echo.
func check(args []string) (bool, error) {
	address, sendTo := "", ""
	for len(args) > 0 {
		if args[0] != "--send-to" {
			address, args = args[0], args[1:]
			continue
		}
		if len(args) < 2 {
			return false, errors.New("--send-to needs an address")
		}
		sendTo, args = args[1], args[2:]
	}
	input := bufio.NewReader(os.Stdin)
	if address == "" {
		fmt.Fprint(os.Stderr, "E-mail address: ")
		line, err := input.ReadString('\n')
		if err != nil && err != io.EOF {
			return false, err
		}
		address = strings.TrimSpace(line)
	}
	password := os.Getenv("LOWMAIL_CHECK_PASSWORD")
	if password == "" {
		fmt.Fprintf(os.Stderr, "Password for %s: ", address)
		var err error
		if password, err = readPassword(input); err != nil {
			return false, fmt.Errorf("reading the password: %w", err)
		}
	}
	config, err := server.ConfigFromEnv()
	if err != nil {
		return false, err
	}
	return server.Check(context.Background(), os.Stdout, config, address, password, sendTo), nil
}

// readPassword reads it without echo, or as a line of input that is not a
// terminal.
func readPassword(input *bufio.Reader) (string, error) {
	if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
		password, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		return string(password), err
	}
	line, err := input.ReadString('\n')
	if err == io.EOF && line != "" {
		err = nil
	}
	return strings.TrimRight(line, "\r\n"), err
}

// logLevel reads LOWMAIL_LOG: a level (debug, info, warn, error, off), or
// filters like "warn,lowmail_server=debug", of which the most detailed one
// about LowMail counts.
func logLevel(filters string) slog.Level {
	const off = slog.LevelError + 100
	levels := map[string]slog.Level{
		"trace": slog.LevelDebug, "debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError, "off": off,
	}
	level, found := slog.LevelInfo, false
	for filter := range strings.SplitSeq(netx.LowerASCII(filters), ",") {
		target, name, ok := strings.Cut(strings.TrimSpace(filter), "=")
		if !ok {
			target, name = "lowmail", target
		}
		if l, known := levels[strings.TrimSpace(name)]; known && strings.HasPrefix(target, "lowmail") && (!found || l < level) {
			level, found = l, true
		}
	}
	return level
}
