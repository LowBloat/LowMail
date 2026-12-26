package testserver_test

import (
	"bytes"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

// imapClient sends commands to the IMAP server and reads the responses.
type imapClient struct {
	*rawClient
	commands int
}

// connectIMAP reads the greeting but does not log in.
func connectIMAP(t *testing.T, server *testserver.Server) *imapClient {
	t.Helper()
	c := &imapClient{rawClient: connect(t, server.IMAPAddr())}
	if greeting := c.line(); !strings.HasPrefix(greeting, "* OK [CAPABILITY IMAP4rev1 ") {
		t.Fatalf("greeting %q", greeting)
	}
	return c
}

func loginIMAP(t *testing.T, server *testserver.Server, user string) *imapClient {
	t.Helper()
	c := connectIMAP(t, server)
	password, _, _ := strings.Cut(user, "@")
	c.ok("LOGIN " + user + " " + password)
	return c
}

// response is the next response, with its literals.
func (c *imapClient) response() string {
	c.t.Helper()
	out := c.line()
	for {
		size, _, ok := wire.LiteralMarker([]byte(out))
		if !ok {
			return out
		}
		out += "\r\n" + string(c.bytes(size))
		rest := c.line()
		out += rest
		if _, _, ok := wire.LiteralMarker([]byte(rest)); !ok {
			return out
		}
	}
}

// command runs a command. It returns the untagged responses without their
// "* ", and the last one without its tag.
func (c *imapClient) command(command string) (untagged []string, end string) {
	c.t.Helper()
	c.commands++
	tag := fmt.Sprintf("c%d ", c.commands)
	c.send(tag + command + "\r\n")
	return c.responses(tag)
}

func (c *imapClient) responses(tag string) (untagged []string, end string) {
	c.t.Helper()
	for {
		response := c.response()
		if end, ok := strings.CutPrefix(response, tag); ok {
			return untagged, end
		}
		response, ok := strings.CutPrefix(response, "* ")
		if !ok {
			c.t.Fatalf("response %q", response)
		}
		untagged = append(untagged, response)
	}
}

// want runs a command whose last response has to start with end, and returns
// the others.
func (c *imapClient) want(end, command string) []string {
	c.t.Helper()
	untagged, got := c.command(command)
	if !strings.HasPrefix(got, end) {
		c.t.Fatalf("%.200s: %s, want %s", command, got, end)
	}
	return untagged
}

func (c *imapClient) ok(command string) []string {
	c.t.Helper()
	return c.want("OK ", command)
}

// only is the single untagged response to a command that succeeds.
func (c *imapClient) only(command string) string {
	c.t.Helper()
	untagged := c.ok(command)
	if len(untagged) != 1 {
		c.t.Fatalf("%.200s: %q", command, untagged)
	}
	return untagged[0]
}

// search runs a SEARCH, SORT or THREAD that answers with numbers.
func (c *imapClient) search(command string) []uint32 {
	c.t.Helper()
	words := strings.Fields(c.only(command))
	numbers := make([]uint32, len(words)-1)
	for i, word := range words[1:] {
		n, err := strconv.ParseUint(word, 10, 32)
		if err != nil {
			c.t.Fatalf("%s: %q", command, words)
		}
		numbers[i] = uint32(n)
	}
	return numbers
}

// fetch runs a FETCH or STORE and returns the items of each response, by name.
func (c *imapClient) fetch(command string) []map[string]any {
	c.t.Helper()
	var out []map[string]any
	for _, response := range c.ok(command) {
		_, items, ok := strings.Cut(response, " FETCH ")
		if !ok {
			c.t.Fatalf("%s: %q", command, response)
		}
		out = append(out, parseItems(c.t, items))
	}
	return out
}

// messages is what STATUS says about the number of messages.
func (c *imapClient) messages(mailbox string) uint64 {
	c.t.Helper()
	return numberAfter(c.t, c.ok("STATUS "+mailbox+" (MESSAGES)"), "MESSAGES")
}

// numberAfter is the number after the key in the first response that has it:
// "HIGHESTMODSEQ 12", "MODSEQ (12)".
func numberAfter(t *testing.T, responses []string, key string) uint64 {
	t.Helper()
	for _, response := range responses {
		if _, rest, ok := strings.Cut(response, key); ok {
			digits, _, _ := strings.Cut(strings.TrimLeft(rest, " ("), " ")
			if n, err := strconv.ParseUint(strings.TrimRight(digits, "])"), 10, 64); err == nil {
				return n
			}
		}
	}
	t.Fatalf("no %s in %q", key, responses)
	return 0
}

func has(responses []string, text string) bool {
	return slices.ContainsFunc(responses, func(r string) bool { return strings.Contains(r, text) })
}

// parseItems reads the items of a FETCH response: a string for an atom, a
// quoted string or a literal, nil for NIL and []any for a list.
func parseItems(t *testing.T, text string) map[string]any {
	t.Helper()
	p := &itemParser{t: t, all: text, rest: text}
	list, ok := p.value().([]any)
	if !ok || len(list)%2 != 0 || p.rest != "" {
		t.Fatalf("items %q", text)
	}
	items := map[string]any{}
	for i := 0; i < len(list); i += 2 {
		items[list[i].(string)] = list[i+1]
	}
	return items
}

type itemParser struct {
	t         *testing.T
	all, rest string
}

func (p *itemParser) fail() {
	p.t.Helper()
	p.t.Fatalf("at %q in %q", p.rest, p.all)
}

func (p *itemParser) value() any {
	p.t.Helper()
	if rest, ok := strings.CutPrefix(p.rest, "("); ok {
		p.rest = rest
		list := []any{}
		for {
			if rest, ok := strings.CutPrefix(p.rest, ")"); ok {
				p.rest = rest
				return list
			}
			if p.rest == "" {
				p.fail()
			}
			list = append(list, p.value())
			p.rest = strings.TrimPrefix(p.rest, " ")
		}
	}
	if marker, rest, ok := strings.Cut(p.rest, "\r\n"); ok && strings.HasPrefix(marker, "{") {
		size, _, ok := wire.LiteralMarker([]byte(marker))
		if !ok || size > len(rest) {
			p.fail()
		}
		p.rest = rest[size:]
		return rest[:size]
	}
	if rest, ok := strings.CutPrefix(p.rest, `"`); ok {
		text, rest, ok := strings.Cut(rest, `"`)
		if !ok || strings.ContainsAny(text, "\\\r\n") {
			p.fail()
		}
		p.rest = rest
		return text
	}
	end, brackets := 0, 0
	for ; end < len(p.rest); end++ {
		c := p.rest[end]
		if brackets == 0 && strings.IndexByte("() ", c) >= 0 {
			break
		}
		switch c {
		case '[':
			brackets++
		case ']':
			brackets--
		}
	}
	atom := p.rest[:end]
	if atom == "" {
		p.fail()
	}
	p.rest = p.rest[end:]
	if atom == "NIL" {
		return nil
	}
	return atom
}

func TestIMAPMailboxes(t *testing.T) {
	server := start(t)
	c := loginIMAP(t, server, alice)
	capabilities := strings.Fields(c.only("CAPABILITY"))
	for _, want := range []string{"IDLE", "MOVE", "UIDPLUS", "SPECIAL-USE", "SORT", "LITERAL+", "QUOTA", "AUTH=PLAIN"} {
		if !slices.Contains(capabilities, want) {
			t.Errorf("no %s in %q", want, capabilities)
		}
	}

	all := c.ok(`LIST "" *`)
	if all[0] != `LIST (\HasNoChildren) "/" "INBOX"` {
		t.Errorf("the first mailbox is %s", all[0])
	}
	for _, want := range []string{
		`(\Sent \HasNoChildren) "/" "Sent"`, `(\Drafts \HasNoChildren) "/" "Drafts"`, `(\Trash \HasNoChildren) "/" "Trash"`,
		`(\Junk \HasNoChildren) "/" "Junk"`, `(\Archive \HasNoChildren) "/" "Archive"`, `(\HasChildren) "/" "Projetos"`,
		`(\HasNoChildren) "/" "Projetos/Relat&APM-rios"`, `(\HasNoChildren) "/" "Projetos/Clientes"`,
	} {
		if !slices.Contains(all, "LIST "+want) {
			t.Errorf("no %s in %q", want, all)
		}
	}
	// "%" stays within one level.
	for _, line := range c.ok(`LIST "" %`) {
		if strings.Contains(line, "Projetos/") {
			t.Error(line)
		}
	}
	if below := c.ok(`LIST Projetos/ %`); len(below) != 2 {
		t.Errorf("%q", below)
	}
	if subscribed := c.ok(`LSUB "" *`); len(subscribed) != len(all) {
		t.Errorf("%d of %d mailboxes are subscribed", len(subscribed), len(all))
	}
	c.ok("UNSUBSCRIBE Archive")
	if subscribed := c.ok(`LSUB "" *`); len(subscribed) != len(all)-1 || has(subscribed, "Archive") {
		t.Errorf("%q", subscribed)
	}
	if marked := c.ok(`LIST "" (Archive Sent) RETURN (SUBSCRIBED)`); !slices.Equal(marked, []string{
		`LIST (\Archive \HasNoChildren) "/" "Archive"`, `LIST (\Sent \HasNoChildren \Subscribed) "/" "Sent"`,
	}) {
		t.Errorf("%q", marked)
	}
	c.ok("SUBSCRIBE Archive")
	if special := c.ok(`LIST (SPECIAL-USE) "" "*"`); len(special) != 5 {
		t.Errorf("%q", special)
	}
	if delimiter := c.only(`LIST "" ""`); delimiter != `LIST (\Noselect) "/" ""` {
		t.Error(delimiter)
	}

	status := c.ok("STATUS INBOX (MESSAGES RECENT UIDNEXT UIDVALIDITY UNSEEN)")
	if n := numberAfter(t, status, "MESSAGES"); n < 55 {
		t.Errorf("INBOX has %d messages", n)
	}
	if numberAfter(t, status, "UNSEEN") == 0 {
		t.Error("everything is read")
	}
	inbox := c.ok("SELECT inbox")
	for _, key := range []string{"UIDNEXT", "UIDVALIDITY"} {
		if a, b := numberAfter(t, status, key), numberAfter(t, inbox, key); a != b {
			t.Errorf("%s %d, %d", key, a, b)
		}
	}
	if !slices.Contains(inbox, fmt.Sprintf("%d EXISTS", numberAfter(t, status, "MESSAGES"))) || !has(inbox, "OK [UNSEEN ") || !has(inbox, `\*)] Flags permitted`) {
		t.Errorf("%q", inbox)
	}
	if other := c.ok("EXAMINE Projetos/Relat&APM-rios"); !slices.Contains(other, "2 EXISTS") {
		t.Errorf("%q", other)
	}

	quota := c.ok("GETQUOTAROOT INBOX")
	if len(quota) != 2 || quota[0] != `QUOTAROOT "INBOX" ""` || numberAfter(t, quota, "STORAGE") == 0 || !strings.HasSuffix(quota[1], " 102400)") {
		t.Errorf("%q", quota)
	}
	if again := c.only(`GETQUOTA ""`); again != quota[1] {
		t.Error(again)
	}
	if bye := c.only("LOGOUT"); !strings.HasPrefix(bye, "BYE ") || !c.closed() {
		t.Error(bye)
	}
}

func TestIMAPFetchesTheDemoMail(t *testing.T) {
	server := start(t)
	c := loginIMAP(t, server, alice)
	total := 0
	for _, line := range c.ok(`LIST "" *`) {
		name := line[strings.LastIndex(line, " ")+1:]
		c.ok("EXAMINE " + name)
		list := c.fetch("UID FETCH 1:* (FLAGS ENVELOPE BODYSTRUCTURE RFC822.SIZE INTERNALDATE BODY.PEEK[HEADER.FIELDS (SUBJECT FROM)])")
		if uint64(len(list)) != c.messages(name) {
			t.Errorf("%s: %d messages", name, len(list))
		}
		for _, m := range list {
			envelope, _ := m["ENVELOPE"].([]any)
			structure, _ := m["BODYSTRUCTURE"].([]any)
			header, _ := m["BODY[HEADER.FIELDS (SUBJECT FROM)]"].(string)
			if len(m) != 7 || m["UID"] == nil || m["RFC822.SIZE"] == "0" || m["INTERNALDATE"] == nil || len(envelope) != 10 || len(structure) < 7 || !strings.Contains(header, "From: ") {
				t.Errorf("%s: %v", name, m)
			}
		}
		total += len(list)
	}
	if total < 75 {
		t.Errorf("%d messages", total)
	}

	c.ok("EXAMINE INBOX")
	list := c.fetch("FETCH 1:* (UID ENVELOPE BODYSTRUCTURE)")
	bySubject := func(subject string) map[string]any {
		t.Helper()
		i := slices.IndexFunc(list, func(m map[string]any) bool {
			got, _ := m["ENVELOPE"].([]any)[1].(string)
			return strings.HasPrefix(got, subject)
		})
		if i < 0 {
			t.Fatalf("no subject %s", subject)
		}
		return list[i]
	}
	// The values of an envelope stay encoded, as with real servers.
	from := bySubject("=?UTF-8?B?")["ENVELOPE"].([]any)[2].([]any)[0].([]any)
	if from[2] != "patricia.lopes" || from[3] != "acme.com.br" {
		t.Errorf("%v", from)
	}
	// A message with an attached PDF.
	contract := bySubject("Contrato revisado em anexo")
	structure := contract["BODYSTRUCTURE"].([]any)
	pdf := structure[1].([]any)
	if structure[2] != "MIXED" || pdf[1] != "PDF" || pdf[5] != "BASE64" || fmt.Sprint(pdf[8]) != "[attachment [filename contrato-revisado.pdf]]" {
		t.Errorf("%v", structure)
	}
	parts := c.fetch("UID FETCH " + contract["UID"].(string) + " (BODY.PEEK[2] BODY.PEEK[1.MIME] BODY.PEEK[]<0.20>)")[0]
	if content, ok := wire.DecodeBase64([]byte(parts["BODY[2]"].(string))); !ok || !bytes.HasPrefix(content, []byte("%PDF-1.4")) {
		t.Errorf("%.40q", content)
	}
	if mime := parts["BODY[1.MIME]"].(string); !strings.HasPrefix(mime, "Content-Type: text/plain") || len(parts["BODY[]<0>"].(string)) != 20 {
		t.Errorf("%q", parts)
	}
}

func TestIMAPSearchAndSort(t *testing.T) {
	server := start(t)
	c := loginIMAP(t, server, alice)
	c.ok("SELECT INBOX")
	unseen, all := c.search("UID SEARCH UNSEEN"), c.search("UID SEARCH ALL")
	if len(unseen) == 0 || uint64(len(all)) != c.messages("INBOX") || len(c.search("UID SEARCH NOT UNSEEN"))+len(unseen) != len(all) {
		t.Errorf("%d unseen of %d", len(unseen), len(all))
	}
	for program, want := range map[string]int{
		// Encoded words are decoded, and the letter case does not count.
		`CHARSET UTF-8 SUBJECT "relatório mensal"`: 1,
		`CHARSET UTF-8 FROM "JOÃO GONÇALVES"`:      1,
		// A message in ISO 8859-1.
		`CHARSET UTF-8 SUBJECT "promoção de verão"`:   1,
		`CHARSET UTF-8 BODY "manutenção do elevador"`: 1,
		"HEADER List-Id rust-br":                      1,
		"BEFORE 1-Jan-2000":                           0,
		"CHARSET UTF-8 SUBJECT {10+}\r\nmigração":     4,
	} {
		if got := c.search("UID SEARCH " + program); len(got) != want {
			t.Errorf("%s: %d", program, got)
		}
	}
	for _, program := range []string{"OR FLAGGED ANSWERED", "SINCE 1-Jan-2000 LARGER 1000"} {
		if len(c.search("UID SEARCH "+program)) == 0 {
			t.Errorf("%s finds nothing", program)
		}
	}

	byDate := c.search("UID SORT (REVERSE DATE) UTF-8 ALL")
	if len(byDate) != len(all) || byDate[0] != slices.Max(all) {
		t.Errorf("%d", byDate)
	}
	if byArrival := c.search("UID SORT (ARRIVAL) UTF-8 ALL"); !slices.IsSorted(byArrival) {
		t.Errorf("%d", byArrival)
	}
	if n := len(c.search("SORT (SUBJECT REVERSE SIZE) UTF-8 SUBJECT servidor")); n < 5 {
		t.Errorf("%d messages about the server", n)
	}
	c.want("NO [BADCHARSET ", "SEARCH CHARSET KOI8-R ALL")
}

func TestIMAPChangesMessagesAndMailboxes(t *testing.T) {
	server := start(t)
	c := loginIMAP(t, server, alice)
	validity := numberAfter(t, c.ok("SELECT INBOX"), "UIDVALIDITY")
	first := c.search("UID SEARCH ALL")[0]

	updated := c.fetch(fmt.Sprintf(`UID STORE %d +FLAGS (\Flagged $Forwarded)`, first))
	if len(updated) != 1 || updated[0]["UID"] != fmt.Sprint(first) || !has([]string{fmt.Sprint(updated[0]["FLAGS"])}, `\Flagged $Forwarded`) {
		t.Errorf("%v", updated)
	}
	if updated := c.fetch(fmt.Sprintf("UID STORE %d -FLAGS.SILENT ($Forwarded)", first)); len(updated) != 0 {
		t.Errorf("%v", updated)
	}
	if flags := c.fetch(fmt.Sprintf(`STORE 1 FLAGS \Seen $One`)); fmt.Sprint(flags) != `[map[FLAGS:[\Seen $One]]]` {
		t.Errorf("%v", flags)
	}

	// A body without PEEK marks the message as read, and the client is told.
	unseen := c.search("UID SEARCH UNSEEN")[0]
	read := c.fetch(fmt.Sprintf("UID FETCH %d BODY[TEXT]", unseen))[0]
	if flags := fmt.Sprint(read["FLAGS"]); read["BODY[TEXT]"] == nil || !strings.Contains(flags, `\Seen`) {
		t.Errorf("%v", read)
	}
	if read := c.fetch(fmt.Sprintf("UID FETCH %d BODY[TEXT]", unseen))[0]; read["FLAGS"] != nil {
		t.Errorf("%v", read)
	}

	// APPEND with a literal that waits for the go-ahead.
	message := sampleMessage("appended sync")
	c.send(fmt.Sprintf("x1 APPEND INBOX (\\Seen) \"07-Oct-2025 10:20:30 -0300\" {%d}\r\n", len(message)))
	if line := c.line(); !strings.HasPrefix(line, "+ ") {
		t.Fatal(line)
	}
	c.send(message + "\r\n")
	if _, end := c.responses("x1 "); !strings.HasPrefix(end, fmt.Sprintf("OK [APPENDUID %d ", validity)) {
		t.Error(end)
	}
	if date := c.fetch("FETCH * INTERNALDATE")[0]["INTERNALDATE"]; date != "07-Oct-2025 10:20:30 -0300" {
		t.Error(date)
	}
	// And one that does not.
	message = sampleMessage("appended nonsync")
	_, end := c.command(fmt.Sprintf("APPEND INBOX (\\Seen $Label1) {%d+}\r\n%s", len(message), message))
	if !strings.HasPrefix(end, fmt.Sprintf("OK [APPENDUID %d ", validity)) {
		t.Fatal(end)
	}
	appended := numberAfter(t, []string{end}, fmt.Sprint(validity))
	if found := c.search(`UID SEARCH SUBJECT "appended nonsync"`); len(found) != 1 || uint64(found[0]) != appended {
		t.Errorf("%d, want %d", found, appended)
	}
	c.want("NO [TRYCREATE]", "APPEND Missing {3+}\r\nabc")

	trash, archive := c.messages("Trash"), c.messages("Archive")
	c.want("OK [COPYUID ", fmt.Sprintf("UID COPY %d Trash", appended))
	if n := c.messages("Trash"); n != trash+1 {
		t.Errorf("%d messages in the trash", n)
	}
	moved := c.ok(fmt.Sprintf("UID MOVE %d Archive", appended))
	if len(moved) != 2 || !strings.HasPrefix(moved[0], "OK [COPYUID ") || !strings.HasSuffix(moved[1], " EXPUNGE") {
		t.Errorf("%q", moved)
	}
	if n := c.messages("Archive"); n != archive+1 || len(c.search(fmt.Sprintf("UID SEARCH UID %d", appended))) != 0 {
		t.Errorf("%d messages in the archive", n)
	}
	c.want("OK No messages moved", fmt.Sprintf("UID MOVE %d Archive", appended))
	c.want("NO [TRYCREATE]", "COPY 1 Missing")

	before := len(c.search("SEARCH ALL"))
	c.ok(fmt.Sprintf(`UID STORE %d +FLAGS.SILENT (\Deleted)`, first))
	if expunged := c.ok("EXPUNGE"); !slices.Equal(expunged, []string{"1 EXPUNGE"}) {
		t.Errorf("%q", expunged)
	}
	uids := c.search("UID SEARCH ALL")
	if len(uids) != before-1 {
		t.Errorf("%d messages of %d", len(uids), before)
	}
	// UID EXPUNGE leaves the other deleted messages alone.
	c.ok(fmt.Sprintf(`UID STORE %d,%d +FLAGS.SILENT (\Deleted)`, uids[0], uids[1]))
	if expunged := c.ok(fmt.Sprintf("UID EXPUNGE %d", uids[0])); !slices.Equal(expunged, []string{"1 EXPUNGE"}) {
		t.Errorf("%q", expunged)
	}
	// CLOSE takes them too, without a word.
	if closed := c.ok("CLOSE"); len(closed) != 0 {
		t.Errorf("%q", closed)
	}
	if n := c.messages("INBOX"); n != uint64(len(uids)-2) {
		t.Errorf("%d messages of %d", n, len(uids))
	}
	c.want("BAD No mailbox selected", "EXPUNGE")

	c.ok("CREATE Teste/Sub/Folha")
	c.ok("RENAME Teste Renomeado")
	var names []string
	for _, line := range c.ok(`LIST "" Renomeado*`) {
		names = append(names, line[strings.LastIndex(line, " ")+1:])
	}
	if !slices.Equal(names, []string{`"Renomeado"`, `"Renomeado/Sub"`, `"Renomeado/Sub/Folha"`}) {
		t.Errorf("%q", names)
	}
	c.want("NO [HASCHILDREN]", "DELETE Renomeado")
	for _, name := range []string{"Renomeado/Sub/Folha", "Renomeado/Sub", "Renomeado"} {
		c.ok("DELETE " + name)
	}
	c.want("NO [NONEXISTENT]", "DELETE Renomeado")
	c.want("NO [ALREADYEXISTS]", "CREATE INBOX")
	c.want("NO [ALREADYEXISTS]", "CREATE Archive")
	// The messages of INBOX move and INBOX stays.
	c.ok("RENAME inbox Old")
	if a, b := c.messages("INBOX"), c.messages("Old"); a != 0 || b != uint64(len(uids)-2) {
		t.Errorf("%d and %d messages", a, b)
	}
}

func TestIMAPExamineChangesNothing(t *testing.T) {
	server := start(t, withoutSeed)
	server.Deliver(alice, "INBOX", []byte(sampleMessage("one")), `\Deleted`)
	c := loginIMAP(t, server, alice)
	for range 2 {
		if lines := c.ok("EXAMINE INBOX"); !slices.Contains(lines, "1 RECENT") || !slices.Contains(lines, "OK [PERMANENTFLAGS ()] Read-only mailbox") {
			t.Errorf("%q", lines)
		}
	}
	if m := c.fetch("FETCH 1 (FLAGS BODY[])")[0]; fmt.Sprint(m["FLAGS"]) != `[\Deleted \Recent]` {
		t.Errorf("%v", m["FLAGS"])
	}
	for _, command := range []string{`STORE 1 +FLAGS (\Seen)`, "EXPUNGE", "MOVE 1 Trash"} {
		c.want("NO Mailbox is read-only", command)
	}
	c.ok("COPY 1 Trash")
	c.ok("CLOSE")
	if lines := c.ok("SELECT INBOX"); !slices.Contains(lines, "1 EXISTS") || !slices.Contains(lines, "1 RECENT") {
		t.Errorf("%q", lines)
	}
	// This session has it as recent now, the next one will not.
	if m := c.fetch("FETCH 1 FLAGS")[0]; fmt.Sprint(m["FLAGS"]) != `[\Deleted \Recent]` {
		t.Errorf("%v", m)
	}
	if lines := loginIMAP(t, server, alice).ok("SELECT INBOX"); !slices.Contains(lines, "0 RECENT") {
		t.Errorf("%q", lines)
	}
}

func TestIMAPIdleAndOtherSessions(t *testing.T) {
	server := start(t)
	watcher, other := loginIMAP(t, server, alice), loginIMAP(t, server, alice)
	watcher.ok("SELECT INBOX")
	other.ok("SELECT INBOX")
	exists := watcher.messages("INBOX")
	expect := func(want string) {
		t.Helper()
		if line := watcher.line(); line != want {
			t.Fatalf("%q, want %q", line, want)
		}
	}

	// IDLE hears about a message as soon as another session or the server
	// has put it there.
	watcher.send("i1 IDLE\r\n")
	expect("+ idling")
	message := sampleMessage("idle wakeup")
	other.ok(fmt.Sprintf("APPEND INBOX {%d+}\r\n%s", len(message), message))
	expect(fmt.Sprintf("* %d EXISTS", exists+1))
	if line := watcher.line(); !strings.HasSuffix(line, " RECENT") {
		t.Error(line)
	}
	server.Deliver(alice, "INBOX", []byte(sampleMessage("delivered")))
	expect(fmt.Sprintf("* %d EXISTS", exists+2))
	if line := watcher.line(); !strings.HasSuffix(line, " RECENT") {
		t.Error(line)
	}
	watcher.send("DONE\r\n")
	expect("i1 OK IDLE terminated")

	// Flags and removals come with the next command. The sequence numbers are
	// right at each step: the fifth message is the fourth after the third is
	// gone.
	other.ok("NOOP")
	uids := other.search("UID SEARCH ALL")
	other.ok(fmt.Sprintf(`UID STORE %d,%d +FLAGS.SILENT (\Deleted)`, uids[2], uids[4]))
	other.ok(fmt.Sprintf(`UID STORE %d +FLAGS.SILENT ($Changed)`, uids[0]))
	other.ok("EXPUNGE")
	// Not with this one, which has sequence numbers.
	if lines := watcher.ok("FETCH 5 UID"); has(lines, "EXPUNGE") || !has(lines, "$Changed)") {
		t.Errorf("%q", lines)
	}
	if lines := watcher.ok("NOOP"); !slices.Equal(lines, []string{"3 EXPUNGE", "4 EXPUNGE"}) {
		t.Errorf("%q", lines)
	}

	// A mailbox that another session has deleted is empty.
	server.Deliver(alice, "Gone", []byte(message))
	server.Deliver(alice, "Gone", []byte(message))
	watcher.ok("SELECT Gone")
	other.ok("DELETE Gone")
	if lines := watcher.ok("NOOP"); !slices.Equal(lines, []string{"2 EXPUNGE", "1 EXPUNGE"}) {
		t.Errorf("%q", lines)
	}
	if lines := watcher.ok("FETCH 1:* FLAGS"); len(lines) != 0 {
		t.Errorf("%q", lines)
	}
}

func TestIMAPIdleEndsWithTheConnection(t *testing.T) {
	server := start(t, withoutSeed)
	idle := func() *imapClient {
		c := loginIMAP(t, server, alice)
		c.ok("SELECT INBOX")
		c.send("i1 IDLE\r\n")
		if line := c.line(); line != "+ idling" {
			t.Fatal(line)
		}
		return c
	}
	c := idle()
	server.DropConnections()
	if !c.closed() {
		t.Error("the server still talks")
	}
	// One client is gone, one waits, and both do not keep the server.
	_ = idle().conn.Close()
	c = idle()
	server.Shutdown()
	if !c.closed() {
		t.Error("the server still talks")
	}
}

func TestIMAPEdgeCases(t *testing.T) {
	server := start(t)
	c := connectIMAP(t, server)
	expect := func(prefixes ...string) {
		t.Helper()
		for _, want := range prefixes {
			if line := c.line(); !strings.HasPrefix(line, want) {
				t.Fatalf("%q, want %q", line, want)
			}
		}
	}
	// A literal that waits, then one that does not.
	c.send("a1 LOGIN {18}\r\n")
	expect("+ ")
	c.send("alice@lowmail.test {5+}\r\nalice\r\n")
	expect("a1 OK")
	// Commands in a row, an unknown one, and one in two pieces.
	c.send("a2 NOOP\r\na3 FROBNICATE\r\na4 SEL")
	time.Sleep(20 * time.Millisecond)
	c.send("ECT inbox\r\n")
	expect("a2 OK", "a3 BAD")
	if lines := c.until("a4 "); !strings.HasPrefix(lines[len(lines)-1], "a4 OK [READ-WRITE]") || !has(lines, "* OK [UIDVALIDITY ") {
		t.Errorf("%q", lines)
	}
	// Nonsense does not end the connection.
	for _, nonsense := range []string{"a5 FETCH", "a5 FETCH x:y FLAGS", "a5 UID FETCH 1 (BODY[9.9.9.HEADERX])", "a5 SEARCH (", `"`, "a5", "a5 UID", "a5 UID NOOP"} {
		c.send(nonsense + "\r\n")
		if line := c.line(); !strings.Contains(line, " BAD ") {
			t.Errorf("%q: %q", nonsense, line)
		}
	}

	c.send("a6 FETCH 1 (BODY.PEEK[]<0.10>)\r\n")
	expect("* 1 FETCH (BODY[]<0> {10}")
	c.bytes(10)
	expect(")", "a6 OK")
	// A part that does not exist is empty, and no error.
	c.send("a7 FETCH 1 (BODY.PEEK[7.3])\r\n")
	expect("* 1 FETCH (BODY[7.3] {0}", ")", "a7 OK")
	if m := c.fetch("FETCH 1 (BODY ENVELOPE)")[0]; len(m) != 2 {
		t.Errorf("%v", m)
	}
	if line := c.only("NAMESPACE"); line != `NAMESPACE (("" "/")) NIL NIL` {
		t.Error(line)
	}
	for _, command := range []string{"ID NIL", `ID ("name" "x" "version" NIL)`} {
		if line := c.only(command); line != `ID ("name" "LowMail Test" "vendor" "LowBloat")` {
			t.Error(line)
		}
	}

	// Hostile commands get their answer, and soon.
	c.want("BAD", "SEARCH "+strings.Repeat("NOT ", 10_000)+"ALL")
	c.want("OK", `LIST "" "`+strings.Repeat("*%", 200)+`x"`)
	c.want("BAD", "APPEND INBOX (\\Seen) \"99-Foo-2025 99:99:99 +zz\u00e9\" {1+}\r\nx")
	c.want("BAD", "FETCH 1 BODY[]<0.99999999999>")
	c.want("BAD", "SEARCH SUBJECT {99999999999999999999}")
	c.want("BAD Literal too large", "APPEND INBOX {67108864}")
	c.send("a8 APPEND INBOX {67108864+}\r\n")
	expect("* BYE Command too long")
	if !c.closed() {
		t.Error("the connection is still open")
	}
}

func TestIMAPAuthentication(t *testing.T) {
	server := start(t)
	c := connectIMAP(t, server)
	c.want("BAD Not authenticated", "SELECT INBOX")
	c.want("BAD Not authenticated", "ENABLE CONDSTORE")
	c.want("NO [AUTHENTICATIONFAILED]", "LOGIN alice@lowmail.test bob")
	c.want("NO Unsupported", "AUTHENTICATE CRAM-MD5")
	c.want("NO [AUTHENTICATIONFAILED]", "AUTHENTICATE PLAIN =")
	c.ok("AUTHENTICATE PLAIN " + plainAuth("ALICE@lowmail.test", "alice"))
	c.want("BAD Already authenticated", "LOGIN a b")

	// With the response after a "+".
	c = connectIMAP(t, server)
	for _, step := range []struct{ response, want string }{
		{plainAuth(bob, "wrong"), "NO "}, {"*", "BAD AUTHENTICATE cancelled"}, {plainAuth(bob, "bob"), "OK "},
	} {
		c.send("c AUTHENTICATE PLAIN\r\n")
		if line := c.line(); line != "+ " {
			t.Fatal(line)
		}
		c.send(step.response + "\r\n")
		if line := c.line(); !strings.HasPrefix(line, "c "+step.want) {
			t.Errorf("%s: %s", step.response, line)
		}
	}
	if lines := c.ok("SELECT INBOX"); !slices.Contains(lines, "3 EXISTS") {
		t.Errorf("%q", lines)
	}
}

func TestIMAPLargeMessage(t *testing.T) {
	server := start(t, withoutSeed)
	c := loginIMAP(t, server, bob)
	line := "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqa2xtbm9wcXJzdHV2d3h5ejAxMjM0\r\n"
	message := "From: Big <big@example.com>\r\nTo: bob@lowmail.test\r\nSubject: Large attachment\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/mixed; boundary=\"big\"\r\n\r\n--big\r\nContent-Type: text/plain\r\n\r\nSee attachment.\r\n--big\r\n" +
		"Content-Type: application/octet-stream; name=\"big.bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		strings.Repeat(line, 30<<20/len(line)) + "--big--\r\n"
	c.ok("SELECT INBOX")
	c.send(fmt.Sprintf("x APPEND INBOX {%d}\r\n", len(message)))
	if line := c.line(); !strings.HasPrefix(line, "+ ") {
		t.Fatal(line)
	}
	c.send(message + "\r\n")
	c.until("x OK")
	if uids := c.search(`UID SEARCH SUBJECT "Large attachment"`); len(uids) != 1 {
		t.Fatal(uids)
	}
	m := c.fetch("UID FETCH 1 (RFC822.SIZE BODYSTRUCTURE BODY.PEEK[])")[0]
	if m["RFC822.SIZE"] != strconv.Itoa(len(message)) || m["BODY[]"] != message || len(m["BODYSTRUCTURE"].([]any)) != 7 {
		t.Errorf("%v %v", m["RFC822.SIZE"], m["BODYSTRUCTURE"])
	}
}

func TestIMAPKeywords(t *testing.T) {
	server := start(t)
	c := loginIMAP(t, server, alice)
	if lines := c.ok("SELECT INBOX"); !has(lines, `\*)]`) {
		t.Errorf("%q", lines)
	}
	uids := c.search("UID SEARCH ALL")
	a, b := uids[0], uids[1]
	c.ok(fmt.Sprintf("UID STORE %d,%d +FLAGS.SILENT ($label_work)", a, b))
	c.ok(fmt.Sprintf("UID STORE %d +FLAGS.SILENT ($label_home)", b))
	if flags := fmt.Sprint(c.fetch(fmt.Sprintf("UID FETCH %d FLAGS", b))[0]["FLAGS"]); !strings.Contains(flags, "$label_work $label_home") {
		t.Error(flags)
	}
	if work := c.search("UID SEARCH KEYWORD $label_work"); !slices.Equal(work, []uint32{a, b}) {
		t.Errorf("%d", work)
	}
	if work := c.search("UID SEARCH KEYWORD $label_work UNKEYWORD $label_home"); !slices.Equal(work, []uint32{a}) {
		t.Errorf("%d", work)
	}

	// A server that takes no new keywords still changes the ones it has.
	server.LockKeywords(true)
	lines := c.ok("SELECT INBOX")
	if has(lines, `\*`) || !has(lines, "$label_work") {
		t.Errorf("%q", lines)
	}
	c.want("NO [CANNOT] Keyword $label_new cannot be stored", fmt.Sprintf("UID STORE %d +FLAGS ($label_new)", a))
	c.want("NO [CANNOT]", fmt.Sprintf("UID STORE %d FLAGS ($label_new)", a))
	c.ok(fmt.Sprintf("UID STORE %d -FLAGS ($label_new)", a))
	c.ok(fmt.Sprintf(`UID STORE %d +FLAGS.SILENT ($label_home $Junk \Seen)`, a))
	c.ok(fmt.Sprintf("UID STORE %d,%d -FLAGS.SILENT ($label_work)", a, b))
	if work := c.search("UID SEARCH KEYWORD $label_work"); len(work) != 0 {
		t.Errorf("%d", work)
	}
	c.want(`BAD Invalid flag \Foo`, `STORE 1 +FLAGS (\Foo)`)
}

func TestIMAPThreads(t *testing.T) {
	server := start(t, withoutSeed)
	deliver := func(id string, references []string, subject string, day int) uint32 {
		header := ""
		if len(references) > 0 {
			header = "References: <" + strings.Join(references, "> <") + ">\r\n"
		}
		return server.Deliver(alice, "Threads", fmt.Appendf(nil, "From: a@example.com\r\nTo: alice@lowmail.test\r\nSubject: %s\r\n"+
			"Date: %d Oct 2025 10:00:00 +0000\r\nMessage-ID: <%s>\r\n%s\r\nbody\r\n", subject, day, id, header))
	}
	a := deliver("a@x", nil, "Plan", 1)
	b := deliver("b@x", []string{"a@x"}, "Re: Plan", 3)
	c := deliver("c@x", []string{"a@x", "b@x"}, "Re: Plan", 6)
	// Two replies to a message that is not in the mailbox.
	d := deliver("d@x", []string{"gone@x"}, "Re: Trip", 2)
	e := deliver("e@x", []string{"gone@x"}, "Re: Trip", 4)
	// The subject joins a reply without references.
	f := deliver("f@x", nil, "Lunch", 7)
	g := deliver("g@x", nil, "Re: Lunch", 8)
	h := deliver("h@x", []string{"a@x"}, "Re: Plan", 5)

	client := loginIMAP(t, server, alice)
	client.ok("SELECT Threads")
	want := fmt.Sprintf("THREAD (%d (%d %d)(%d))((%d)(%d))(%d %d)", a, b, c, h, d, e, f, g)
	if got := client.only("UID THREAD REFERENCES UTF-8 ALL"); got != want {
		t.Errorf("%s, want %s", got, want)
	}
	if got := client.only("THREAD REFERENCES US-ASCII SUBJECT lunch"); got != "THREAD (6 7)" {
		t.Error(got)
	}
	if got := client.only("UID THREAD REFERENCES UTF-8 SUBJECT nothing-like-this"); got != "THREAD" {
		t.Error(got)
	}
	client.want("BAD", "UID THREAD ORDEREDSUBJECT UTF-8 ALL")
	client.want("NO [BADCHARSET", "UID THREAD REFERENCES KOI8-R ALL")
}

func TestIMAPCondstoreAndQresync(t *testing.T) {
	server := start(t)
	c := loginIMAP(t, server, alice)
	if line := c.only("CAPABILITY"); !strings.HasSuffix(line, " ENABLE CONDSTORE QRESYNC") {
		t.Error(line)
	}
	// SELECT says nothing about mod-sequences until ENABLE turns them on.
	if lines := c.ok("SELECT INBOX"); has(lines, "HIGHESTMODSEQ") {
		t.Errorf("%q", lines)
	}
	if line := c.only("ENABLE QRESYNC X-UNKNOWN"); line != "ENABLED QRESYNC" {
		t.Error(line)
	}
	lines := c.ok("SELECT INBOX")
	validity, before := numberAfter(t, lines, "UIDVALIDITY"), numberAfter(t, lines, "HIGHESTMODSEQ")
	if n, ok := server.HighestModSeq(alice, "INBOX"); !ok || n != before {
		t.Errorf("%d, want %d", before, n)
	}
	since := fmt.Sprintf("UID FETCH 1:* (FLAGS) (CHANGEDSINCE %d VANISHED)", before)
	if lines := c.ok(since); len(lines) != 0 {
		t.Errorf("%q", lines)
	}

	// Another session flags one message and removes one.
	other := loginIMAP(t, server, alice)
	other.ok("SELECT INBOX")
	uids := other.search("UID SEARCH ALL")
	flagged, gone := uids[0], uids[1]
	other.ok(fmt.Sprintf(`UID STORE %d +FLAGS.SILENT ($Changed)`, flagged))
	other.ok(fmt.Sprintf(`UID STORE %d +FLAGS.SILENT (\Deleted)`, gone))
	other.ok(fmt.Sprintf("UID EXPUNGE %d", gone))
	now, _ := server.HighestModSeq(alice, "INBOX")
	if now <= before {
		t.Errorf("%d after %d", now, before)
	}
	// Both changes come as asked for, and once more as news for the session.
	lines = c.ok(since)
	if len(lines) != 4 || lines[0] != fmt.Sprintf("VANISHED (EARLIER) %d", gone) || lines[2] != fmt.Sprintf("VANISHED %d", gone) || lines[3] != lines[1] {
		t.Fatalf("%q", lines)
	}
	if !strings.HasPrefix(lines[1], fmt.Sprintf("1 FETCH (UID %d FLAGS (", flagged)) || !strings.Contains(lines[1], "$Changed") || numberAfter(t, lines[1:], "MODSEQ") <= before {
		t.Error(lines[1])
	}

	// A new connection catches up in its SELECT.
	fresh := loginIMAP(t, server, alice)
	resync := fmt.Sprintf("SELECT INBOX (QRESYNC (%d %d))", validity, before)
	fresh.want("BAD QRESYNC is not enabled", resync)
	fresh.ok("ENABLE QRESYNC")
	lines = fresh.ok(resync)
	if !slices.Contains(lines, fmt.Sprintf("VANISHED (EARLIER) %d", gone)) || !has(lines, fmt.Sprintf("FETCH (UID %d ", flagged)) || numberAfter(t, lines, "HIGHESTMODSEQ") != now {
		t.Errorf("%q", lines)
	}
	// Only the messages it knows, or none under another UIDVALIDITY.
	lines = fresh.ok(fmt.Sprintf("SELECT INBOX (QRESYNC (%d %d %d (1 %d)))", validity, before, gone, uids[0]))
	if !has(lines, "VANISHED") || has(lines, "FETCH") {
		t.Errorf("%q", lines)
	}
	if lines := fresh.ok(fmt.Sprintf("SELECT INBOX (QRESYNC (%d %d))", validity+1, before)); has(lines, "VANISHED") || has(lines, "FETCH") {
		t.Errorf("%q", lines)
	}
	if n := numberAfter(t, fresh.ok("STATUS INBOX (HIGHESTMODSEQ MESSAGES)"), "HIGHESTMODSEQ"); n != now {
		t.Errorf("%d, want %d", n, now)
	}
	if n := numberAfter(t, fresh.ok(fmt.Sprintf("UID FETCH %d (MODSEQ)", flagged)), "MODSEQ"); n <= before {
		t.Errorf("%d after %d", n, before)
	}
	// The own changes have their mod-sequence as well.
	if lines := fresh.ok(`STORE 1 +FLAGS ($Again)`); numberAfter(t, lines, "MODSEQ") != now+1 {
		t.Errorf("%q", lines)
	}

	// A server without all that.
	server.SetCondstore(false)
	plain := loginIMAP(t, server, alice)
	if line := plain.only("CAPABILITY"); strings.Contains(line, "CONDSTORE") {
		t.Error(line)
	}
	if line := plain.only("ENABLE QRESYNC"); line != "ENABLED" {
		t.Error(line)
	}
	plain.ok("SELECT INBOX")
	for _, command := range []string{"UID FETCH 1:* (FLAGS) (CHANGEDSINCE 1)", "FETCH 1 MODSEQ", "STATUS INBOX (HIGHESTMODSEQ)", "SELECT INBOX (CONDSTORE)"} {
		plain.want("BAD", command)
	}
}

func TestIMAPUIDValidityReset(t *testing.T) {
	server := start(t, withoutSeed)
	for _, subject := range []string{"one", "two", "three"} {
		server.Deliver(alice, "Archive", []byte(sampleMessage(subject)))
	}
	c := loginIMAP(t, server, alice)
	before := numberAfter(t, c.ok("SELECT Archive"), "UIDVALIDITY")
	c.ok(`STORE 1 +FLAGS.SILENT (\Deleted)`)
	c.ok("EXPUNGE")
	after := server.ResetUIDValidity(alice, "Archive")
	if uint64(after) == before {
		t.Error("the UIDVALIDITY is the same")
	}
	// The session loses every message it knew.
	if lines := c.ok("NOOP"); !slices.Equal(lines, []string{"2 EXPUNGE", "1 EXPUNGE"}) {
		t.Errorf("%q", lines)
	}
	if n := numberAfter(t, c.ok("SELECT Archive"), "UIDVALIDITY"); n != uint64(after) {
		t.Errorf("%d, want %d", n, after)
	}
	if uids := c.search("UID SEARCH ALL"); !slices.Equal(uids, []uint32{1, 2}) {
		t.Errorf("%d", uids)
	}
}
