// Command lowmail-testserver runs the test mail server, with everything in
// memory, until Ctrl+C.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"github.com/LowBloat/LowMail/internal/testserver"
)

const usage = `Usage: lowmail-testserver [--bind ADDR] [--imap-port N] [--smtp-port N] [--sieve-port N] [--dav-port N] [--no-seed] [--user EMAIL:PASSWORD]...

In-memory IMAP/SMTP/ManageSieve/CalDAV/CardDAV server for LowMail development (plain TCP, no TLS).
Ports set to 0 pick a free port. --user replaces the default accounts.`

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: logLevel(os.Getenv("RUST_LOG"))})))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	// A second Ctrl+C ends the process at once.
	context.AfterFunc(ctx, stop)
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

// run serves until ctx ends.
func run(ctx context.Context, args []string, out io.Writer) error {
	config, err := parseArgs(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(out, usage)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w\n\n%s", err, usage)
	}
	server, err := testserver.Start(config)
	if err != nil {
		return err
	}
	defer server.Shutdown()

	fmt.Fprintln(out, "LowMail test server (plain TCP, no TLS)")
	fmt.Fprintln(out, "  IMAP       ", server.IMAPAddr())
	fmt.Fprintln(out, "  SMTP       ", server.SMTPAddr())
	fmt.Fprintln(out, "  ManageSieve", server.SieveAddr())
	fmt.Fprintf(out, "  CalDAV      http://%s/\n", server.DAVAddr())
	fmt.Fprintln(out, "Accounts (login = full email address):")
	for _, user := range config.Users {
		fmt.Fprintf(out, "  %s / %s\n", user.Email, user.Password)
	}
	if config.SeedDemoData {
		fmt.Fprintln(out, "Demo data seeded for", config.Users[0].Email)
	}
	fmt.Fprintln(out, "Press Ctrl+C to stop.")

	<-ctx.Done()
	fmt.Fprintln(out, "Shutting down...")
	return nil
}

func parseArgs(args []string) (testserver.Config, error) {
	config := testserver.DefaultConfig()
	config.DAVPort = 5232
	flags := flag.NewFlagSet("lowmail-testserver", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.TextVar(&config.Bind, "bind", config.Bind, "")
	for name, port := range map[string]*uint16{
		"imap-port": &config.IMAPPort, "smtp-port": &config.SMTPPort, "sieve-port": &config.SievePort, "dav-port": &config.DAVPort,
	} {
		flags.Func(name, "", func(value string) error {
			n, err := strconv.ParseUint(value, 10, 16)
			*port = uint16(n)
			return err
		})
	}
	noSeed := flags.Bool("no-seed", false, "")
	var users []testserver.User
	flags.Func("user", "", func(value string) error {
		email, password, ok := strings.Cut(value, ":")
		if !ok {
			return errors.New("not EMAIL:PASSWORD")
		}
		users = append(users, testserver.User{Email: email, Password: password})
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return config, err
	}
	if flags.NArg() > 0 {
		return config, fmt.Errorf("unknown argument %s", flags.Arg(0))
	}
	config.SeedDemoData = !*noSeed
	if users != nil {
		config.Users = users
	}
	return config, nil
}

// logLevel reads RUST_LOG, a name older than this program: a level, alone or
// as in "lowmail_testserver=debug".
func logLevel(filter string) slog.Level {
	if _, name, ok := strings.Cut(filter, "="); ok {
		filter = name
	}
	if filter == "trace" {
		return slog.LevelDebug
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(filter)); err != nil {
		return slog.LevelInfo
	}
	return level
}
