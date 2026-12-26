package sieved

import (
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

func TestQuote(t *testing.T) {
	if got := quote("a \"b\" \\\r\n"); got != `"a \"b\" \\"` {
		t.Errorf("got %s", got)
	}
	if got := no("ACTIVE", "x"); got != "NO (ACTIVE) \"x\"\r\n" {
		t.Errorf("got %s", got)
	}
}

// dialog sends everything at once and returns what the server says after its
// greeting, until it closes the connection.
func dialog(t *testing.T, store *mailstore.Store, text string) string {
	t.Helper()
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		Handle(t.Context(), server, store)
	}()
	go func() { _, _ = io.WriteString(client, text) }()
	_ = client.SetReadDeadline(time.Now().Add(10 * time.Second))
	out, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("after %q: %v", out, err)
	}
	got, ok := strings.CutPrefix(string(out), capabilities+"OK \"LowMail ManageSieve ready\"\r\n")
	if !ok {
		t.Fatalf("greeting %q", out)
	}
	return got
}

func newStore() *mailstore.Store {
	return mailstore.New([]mailstore.User{{Email: "Ana@x", Password: "a"}})
}

func plain(user, password string) string {
	return `"` + wire.EncodeBase64([]byte("\x00"+user+"\x00"+password)) + `"`
}

const bye = "OK \"Logout completed\"\r\n"

func TestAuthentication(t *testing.T) {
	const accepted = "OK \"Authenticated\"\r\n"
	const failed = "NO \"Authentication failed\"\r\n"
	const first = "NO \"Authenticate first\"\r\n"
	for _, tt := range []struct{ name, text, want string }{
		{"before it", "listscripts\r\n\r\nBOGUS\r\n\"x\"\r\nNOOP\r\nnoop {2+}\r\na\"\r\nSTARTTLS\r\n",
			first + first + first + "OK \"Done\"\r\nOK (TAG \"a\\\"\") \"Done\"\r\nNO \"TLS is not supported by this test server\"\r\n"},
		{"at once", "AUTHENTICATE \"plain\" " + plain("ana@X", "a") + "\r\nAUTHENTICATE \"PLAIN\"\r\nUNAUTHENTICATE\r\nLISTSCRIPTS\r\n",
			accepted + "NO \"Already authenticated\"\r\nOK \"Unauthenticate completed\"\r\n" + first},
		{"after a challenge", "AUTHENTICATE \"PLAIN\" \r\n" + plain("ana@x", "a") + "\r\n", "\"\"\r\n" + accepted},
		{"as a literal", "AUTHENTICATE {5+}\r\nPLAIN {12+}\r\n" + strings.Trim(plain("ana@x", "a"), `"`) + "\r\n", accepted},
		{"wrong", "AUTHENTICATE \"PLAIN\" " + plain("ana@x", "b") + "\r\nAUTHENTICATE \"PLAIN\" \"!\"\r\nAUTHENTICATE \"XOAUTH2\" \"!\"\r\n", failed + failed + failed},
		{"no string", "AUTHENTICATE PLAIN\r\nAUTHENTICATE\r\nAUTHENTICATE \"LOGIN\"\r\nAUTHENTICATE \"PLAIN\" x\r\nAUTHENTICATE \"PLAIN\"\r\nx\r\nAUTHENTICATE \"PLAIN\" \"*\"\r\n",
			strings.Repeat("NO \"Syntax: AUTHENTICATE \\\"PLAIN\\\" [initial-response]\"\r\n", 2) + "NO \"Unsupported SASL mechanism\"\r\n" +
				"NO \"Invalid SASL response\"\r\n\"\"\r\nNO \"Invalid SASL response\"\r\nNO \"Authentication aborted\"\r\n"},
	} {
		if got := dialog(t, newStore(), tt.text+"LOGOUT\r\n"); got != tt.want+bye {
			t.Errorf("%s:\ngot  %q\nwant %q", tt.name, got, tt.want+bye)
		}
	}
}

func TestScripts(t *testing.T) {
	const missing = "NO (NONEXISTENT) \"There is no script by that name\"\r\n"
	for _, tt := range []struct {
		name, text, want string
		scripts          []mailstore.SieveScript
	}{
		{"put", "PUTSCRIPT \"a\" \"keep;\"\r\nPUTSCRIPT \"b\" {7}\r\nstop;\r\n\r\nPUTSCRIPT \"a\" \"stop;\"\r\nLISTSCRIPTS\r\nGETSCRIPT \"b\"\r\n",
			strings.Repeat("OK \"Putscript completed\"\r\n", 3) + "\"a\"\r\n\"b\"\r\nOK \"Listscripts completed\"\r\n{7}\r\nstop;\r\n\r\nOK \"Getscript completed\"\r\n",
			[]mailstore.SieveScript{{Name: "a", Content: "stop;"}, {Name: "b", Content: "stop;\r\n"}}},
		{"put refused", "PUTSCRIPT \"\" \"keep;\"\r\nPUTSCRIPT \"a\" \" \"\r\nPUTSCRIPT \"a\"\r\nPUTSCRIPT a \"b\"\r\nPUTSCRIPT \"a\" \"b\" c\r\nCHECKSCRIPT \"\"\r\n",
			"NO \"Script name must not be empty\"\r\nNO \"Script is empty\"\r\nNO \"Syntax error: expected space\"\r\nNO \"Syntax error: expected string\"\r\n" +
				"NO \"Syntax error: unexpected extra arguments\"\r\nNO \"Script is empty\"\r\n", nil},
		{"one is active", "PUTSCRIPT \"a\" \"x\"\r\nPUTSCRIPT \"b\" \"x\"\r\nSETACTIVE \"a\"\r\nSETACTIVE \"b\"\r\nSETACTIVE \"c\"\r\nLISTSCRIPTS\r\nDELETESCRIPT \"b\"\r\nDELETESCRIPT \"a\"\r\n",
			strings.Repeat("OK \"Putscript completed\"\r\n", 2) + strings.Repeat("OK \"Setactive completed\"\r\n", 2) + missing +
				"\"a\"\r\n\"b\" ACTIVE\r\nOK \"Listscripts completed\"\r\nNO (ACTIVE) \"You may not delete an active script\"\r\nOK \"Deletescript completed\"\r\n",
			[]mailstore.SieveScript{{Name: "b", Content: "x", Active: true}}},
		{"none is active", "PUTSCRIPT \"a\" \"x\"\r\nSETACTIVE \"a\"\r\nSETACTIVE \"\"\r\nDELETESCRIPT \"a\"\r\nDELETESCRIPT \"a\"\r\n",
			"OK \"Putscript completed\"\r\nOK \"Setactive completed\"\r\nOK \"No script is active now\"\r\nOK \"Deletescript completed\"\r\n" + missing, nil},
		{"rename", "PUTSCRIPT \"a\" \"x\"\r\nPUTSCRIPT \"b\" \"y\"\r\nRENAMESCRIPT \"a\" \"b\"\r\nRENAMESCRIPT \"c\" \"d\"\r\nRENAMESCRIPT \"a\" \"c\"\r\n",
			strings.Repeat("OK \"Putscript completed\"\r\n", 2) + "NO (ALREADYEXISTS) \"A script with that name already exists\"\r\n" + missing + "OK \"Renamescript completed\"\r\n",
			[]mailstore.SieveScript{{Name: "c", Content: "x"}, {Name: "b", Content: "y"}}},
		{"space", "HAVESPACE \"a\" 1048576\r\nHAVESPACE \"a\" 1048577\r\nHAVESPACE \"a\" x\r\nHAVESPACE 1\r\n",
			"OK \"Putscript would succeed\"\r\nNO (QUOTA/MAXSIZE) \"Script too large\"\r\nNO \"Syntax error: expected number\"\r\nNO \"Syntax error: expected string\"\r\n", nil},
		{"others", "BOGUS\r\nGETSCRIPT \"a\"\r\nGETSCRIPT\r\nCHECKSCRIPT \"é\"\r\nCAPABILITY\r\n",
			"NO \"Unknown command\"\r\n" + missing + "NO \"Syntax error: expected space\"\r\nOK \"Script is valid\"\r\n" + capabilities + "OK \"Capability completed\"\r\n", nil},
	} {
		store := newStore()
		want := "OK \"Authenticated\"\r\n" + tt.want + bye
		if got := dialog(t, store, "AUTHENTICATE \"PLAIN\" "+plain("ana@x", "a")+"\r\n"+tt.text+"LOGOUT\r\n"); got != want {
			t.Errorf("%s:\ngot  %q\nwant %q", tt.name, got, want)
		}
		scripts := store.Lock().Account("ana@x").Scripts
		store.Unlock()
		if len(scripts)+len(tt.scripts) > 0 && !reflect.DeepEqual(scripts, tt.scripts) {
			t.Errorf("%s: %+v", tt.name, scripts)
		}
	}
}

// The connection ends without a word.
func TestTooLarge(t *testing.T) {
	for name, text := range map[string]string{
		"line":    strings.Repeat("x", 2*maxLine),
		"literal": "NOOP {1048577+}\r\n",
	} {
		if got := dialog(t, newStore(), text); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}
