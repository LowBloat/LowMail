package testserver_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/LowBloat/LowMail/internal/testserver"
)

func TestManageScripts(t *testing.T) {
	const script = "require [\"fileinto\"];\r\nif header :contains \"subject\" \"[rust-br]\" {\r\n  fileinto \"Listas\";\r\n}\r\n"
	server := start(t, withoutSeed)
	c := connect(t, server.SieveAddr())
	command := func(line, want string) {
		t.Helper()
		c.send(line + "\r\n")
		if reply := c.line(); !strings.HasPrefix(reply, want) {
			t.Errorf("%s: %q, want %s", line, reply, want)
		}
	}
	greeting := c.until("OK")
	for _, want := range []string{`"IMPLEMENTATION" "LowMail Test"`, `"SASL" "PLAIN XOAUTH2 OAUTHBEARER"`, `"VERSION" "1.0"`} {
		if !slices.Contains(greeting, want) {
			t.Errorf("the greeting has no %s", want)
		}
	}
	if !slices.ContainsFunc(greeting, func(l string) bool { return strings.HasPrefix(l, `"SIEVE" "fileinto reject envelope vacation`) }) {
		t.Errorf("greeting %q", greeting)
	}

	command("LISTSCRIPTS", "NO")
	command(fmt.Sprintf(`AUTHENTICATE "PLAIN" "%s"`, plainAuth(alice, "alice")), "OK")
	command(fmt.Sprintf("PUTSCRIPT \"lists\" {%d+}\r\n%s", len(script), script), "OK")
	command(`PUTSCRIPT "other" "keep;"`, "OK")
	command(`PUTSCRIPT "empty" ""`, "NO")
	command(`CHECKSCRIPT "keep;"`, "OK")
	command(`SETACTIVE "lists"`, "OK")
	c.send("LISTSCRIPTS\r\n")
	if lines := c.until("OK"); len(lines) != 3 || lines[0] != `"lists" ACTIVE` || lines[1] != `"other"` {
		t.Errorf("LISTSCRIPTS: %q", lines)
	}
	command(`GETSCRIPT "lists"`, fmt.Sprintf("{%d}", len(script)))
	if got := string(c.bytes(len(script))); got != script {
		t.Errorf("GETSCRIPT: %q", got)
	}
	if lines := c.until("OK"); len(lines) != 2 || lines[0] != "" {
		t.Errorf("GETSCRIPT ends with %q", lines)
	}
	command(`DELETESCRIPT "lists"`, "NO (ACTIVE)")
	command(`GETSCRIPT "missing"`, "NO (NONEXISTENT)")
	command(`RENAMESCRIPT "other" "renamed"`, "OK")
	command(`HAVESPACE "x" 1000`, "OK")
	command(`NOOP "t1"`, `OK (TAG "t1") "Done"`)
	c.send("CAPABILITY\r\n")
	if lines := c.until("OK"); len(lines) != 6 {
		t.Errorf("CAPABILITY: %q", lines)
	}
	if got := server.SieveScripts(alice); !slices.Equal(got, []testserver.SieveScript{
		{Name: "lists", Content: script, Active: true}, {Name: "renamed", Content: "keep;"},
	}) {
		t.Errorf("scripts %+v", got)
	}
	command(`SETACTIVE ""`, "OK")
	command(`DELETESCRIPT "lists"`, "OK")
	command("LOGOUT", "OK")
	if !c.closed() {
		t.Error("LOGOUT closes the connection")
	}

	// The response as a literal, after an empty challenge.
	c = connect(t, server.SieveAddr())
	c.until("OK")
	command(`AUTHENTICATE "PLAIN"`, `""`)
	response := plainAuth(bob, "bob")
	command(fmt.Sprintf("{%d+}\r\n%s", len(response), response), "OK")
	c.send("LISTSCRIPTS\r\n")
	if lines := c.until("OK"); len(lines) != 1 {
		t.Errorf("Bob has scripts: %q", lines)
	}
}
