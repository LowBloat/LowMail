package seed

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"image/png"
	"io"
	"maps"
	"mime/quotedprintable"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
)

const (
	alice = "alice@lowmail.test"
	bob   = "bob@lowmail.test"
)

// seeded is the state of a store with the demo mail for the users.
func seeded(t *testing.T, now time.Time, emails ...string) *mailstore.State {
	t.Helper()
	var users []mailstore.User
	for _, email := range emails {
		users = append(users, mailstore.User{Email: email})
	}
	store := mailstore.New(users)
	Seed(store, users, now)
	state := store.Lock()
	t.Cleanup(store.Unlock)
	return state
}

func TestSeed(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	state := seeded(t, now, "Alice@lowmail.test", bob)
	counts := map[string]int{
		"INBOX": 79, "Sent": 4, "Drafts": 1, "Trash": 1, "Junk": 3, "Archive": 3,
		"Projetos": 1, "Projetos/Clientes": 3, "Projetos/Relat&APM-rios": 2,
	}
	got := map[string]int{}
	ids := map[string]bool{}
	for name, mailbox := range state.Account(alice).Mailboxes {
		got[name] = len(mailbox.Messages)
		for i, m := range mailbox.Messages {
			raw, meta := m.Data.Raw, m.Data.Meta()
			if bytes.Count(raw, []byte("\n")) != bytes.Count(raw, []byte("\r\n")) || bytes.Count(raw, []byte("\r")) != bytes.Count(raw, []byte("\r\n")) {
				t.Errorf("%s %d: a line break is not CRLF", name, m.UID)
			}
			if m.UID != uint32(i+1) || m.Recent || len(meta.BodyStructure) == 0 {
				t.Errorf("%s %d: %+v", name, i, m)
			}
			if i > 0 && m.InternalDate.Before(mailbox.Messages[i-1].InternalDate) {
				t.Errorf("%s %d is older than the one before it", name, m.UID)
			}
			if meta.Sent == nil || meta.Sent.Unix != m.InternalDate.Unix() || !m.InternalDate.Before(now) {
				t.Errorf("%s %d: sent %v, arrived %s", name, m.UID, meta.Sent, m.InternalDate)
			}
			id := regexp.MustCompile(`(?m)^Message-ID: (<\S+>)\r$`).FindSubmatch(m.Data.Header())
			if id == nil || ids[string(id[1])] {
				t.Errorf("%s %d: message id %q", name, m.UID, id)
				continue
			}
			ids[string(id[1])] = true
		}
	}
	if !maps.Equal(got, counts) {
		t.Errorf("got %v", got)
	}

	contains := func(m mailstore.Message, text string) bool { return bytes.Contains(m.Data.Raw, []byte(text)) }
	inbox := state.Mailbox(alice, "INBOX").Messages
	if !slices.ContainsFunc(inbox, func(m mailstore.Message) bool {
		return contains(m, "List-Unsubscribe-Post: List-Unsubscribe=One-Click") && contains(m, "<mailto:sair@") && contains(m, "List-Id:")
	}) {
		t.Error("no newsletter with every way to unsubscribe")
	}
	if !slices.ContainsFunc(inbox, func(m mailstore.Message) bool {
		return contains(m, "List-Unsubscribe: <https://eventos-tech") && !contains(m, "List-Unsubscribe-Post")
	}) {
		t.Error("no newsletter with only a page to unsubscribe")
	}

	if n := len(state.Account(bob).Mailboxes); n != 6 {
		t.Errorf("Bob has %d mailboxes", n)
	}
	if messages := state.Mailbox(bob, "INBOX").Messages; len(messages) != 3 || !contains(messages[2], "To: Bob <bob@lowmail.test>\r\n") {
		t.Errorf("Bob has %d messages", len(messages))
	}
}

// The programs and tests that use the demo count on its texts. After a change
// that is meant, put the new sum here.
func TestDemoStaysTheSame(t *testing.T) {
	state := seeded(t, time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC), alice, bob)
	hash := sha256.New()
	for _, user := range []string{alice, bob} {
		mailboxes := state.Account(user).Mailboxes
		for _, name := range slices.Sorted(maps.Keys(mailboxes)) {
			for _, m := range mailboxes[name].Messages {
				fmt.Fprintf(hash, "%s %s %d %q %s %d\n%s", user, name, m.UID, m.Flags, m.InternalDate.Format(time.RFC3339), m.Size(), m.Data.Raw)
			}
		}
	}
	const want = "2130f3f84a96b82ac6b16c66fa6dc93eec17ef71a137683ed675df859b7ee3ad"
	if got := hex.EncodeToString(hash.Sum(nil)); got != want {
		t.Errorf("the demo mail has changed: %s", got)
	}
}

func TestSeedDates(t *testing.T) {
	// It is still the evening before at -03:00.
	state := seeded(t, time.Date(2026, 3, 1, 1, 30, 9, 0, time.UTC), alice)
	messages := state.Mailbox(alice, "INBOX").Messages
	newest := messages[len(messages)-1]
	if got := newest.InternalDate.Format(time.RFC3339); got != "2026-02-28T22:10:09-03:00" {
		t.Errorf("arrived %s", got)
	}
	if !bytes.HasPrefix(newest.Data.Raw, []byte("Date: Sat, 28 Feb 2026 22:10:09 -0300\r\n")) {
		t.Errorf("got %.60q", newest.Data.Raw)
	}
	for _, m := range messages {
		if bytes.Contains(m.Data.Raw, []byte("UID:roadmap-q1.seed")) {
			for _, want := range []string{"DTSTAMP:20260301T013009Z\r\n", "DTSTART;TZID=America/Sao_Paulo:20260303T140000\r\n"} {
				if !bytes.Contains(m.Data.Raw, []byte(want)) {
					t.Errorf("the invitation lacks %q", want)
				}
			}
			return
		}
	}
	t.Error("no invitation")
}

func TestOwner(t *testing.T) {
	for email, want := range map[string]string{
		"Alice@LowMail.test": "Alice <alice@lowmail.test>",
		"a.b@x.test":         `"A.b" <a.b@x.test>`,
		"@x.test":            "User <@x.test>",
		"ßa":                 "SSa <ßa>",
	} {
		if got := newOwner(email, time.Time{}).addr; got != want {
			t.Errorf("%s: %q", email, got)
		}
	}
}

func TestEncodedWords(t *testing.T) {
	const text = "Atualização importante sobre a política de privacidade e termos de uso"
	encoded := encodedWords(text)
	for word := range strings.SplitSeq(encoded, "\r\n ") {
		if len(word) > 75 {
			t.Errorf("%d characters: %s", len(word), word)
		}
	}
	if got := mailstore.DecodeText([]byte(encoded)); got != text {
		t.Errorf("got %q", got)
	}
}

func TestSubjectField(t *testing.T) {
	long := strings.Repeat("x", 80)
	for subject, want := range map[string]string{
		"":               "Subject: \r\n",
		"Hello  world":   "Subject: Hello  world\r\n",
		long:             "Subject: " + long + "\r\n",
		"a " + long:      "Subject: a\r\n " + long + "\r\n",
		"Ação = 1_2":     "Subject: =?UTF-8?Q?A=C3=A7=C3=A3o_=3D_1=5F2?=\r\n",
		long[:67] + " y": "Subject: " + long[:67] + "\r\n y\r\n",
		long[:66] + " y": "Subject: " + long[:66] + "\r\n y\r\n",
		long[:65] + " y": "Subject: " + long[:65] + " y\r\n",
	} {
		if got := subjectField(subject); got != want {
			t.Errorf("%q: %q", subject, got)
		}
	}
}

func TestAddr(t *testing.T) {
	for _, c := range []struct{ name, email, want string }{
		{"", "a@x", "a@x"},
		{"Ana Maria", "a@x", "Ana Maria <a@x>"},
		{`Ana "x", M.`, "a@x", `"Ana \"x\", M." <a@x>`},
		{"João", "a@x", "=?UTF-8?Q?Jo=C3=A3o?= <a@x>"},
	} {
		if got := addr(c.name, c.email); got != c.want {
			t.Errorf("%q: %q", c.name, got)
		}
	}
}

func TestQuotedPrintable(t *testing.T) {
	for text, want := range map[string]string{
		"a = b\tc\n\nç":               "a =3D b\tc\r\n\r\n=C3=A7",
		"end \nend\t\n ":              "end=20\r\nend=09\r\n=20",
		strings.Repeat("a", 75):       strings.Repeat("a", 75),
		strings.Repeat("a", 76):       strings.Repeat("a", 75) + "=\r\na",
		strings.Repeat("a", 73) + "=": strings.Repeat("a", 73) + "=\r\n=3D",
	} {
		if got := quotedPrintable(text); got != want {
			t.Errorf("%q: %q", text, got)
		}
	}
	text := strings.Repeat("á", 60)
	encoded := quotedPrintable(text)
	for line := range strings.SplitSeq(encoded, "\r\n") {
		if len(line) > 76 {
			t.Errorf("%d characters: %s", len(line), line)
		}
	}
	if got, err := io.ReadAll(quotedprintable.NewReader(strings.NewReader(encoded))); err != nil || string(got) != text {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestMultipart(t *testing.T) {
	want := "Content-Type: multipart/mixed; boundary=\"b\"\r\n\r\nThis is a multi-part message in MIME format.\r\n" +
		"\r\n--b\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\nç\r\n" +
		"\r\n--b\r\nContent-Type: x/y; name=\"f\"\r\nContent-Disposition: attachment; filename=\"f\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		base64.StdEncoding.EncodeToString(make([]byte, 57)) + "\r\nAA==\r\n--b--\r\n"
	if got := multipart("mixed", "b", text8Bit("ç\n"), attachment("x/y", "f", string(make([]byte, 58)))); got != want {
		t.Errorf("got %q", got)
	}
}

func TestPNG(t *testing.T) {
	for data, size := range map[string][2]int{gradientPNG(): {48, 32}, logoPNG(): {32, 32}} {
		img, err := png.Decode(strings.NewReader(data))
		if err != nil {
			t.Error(err)
			continue
		}
		if got := img.Bounds().Size(); got.X != size[0] || got.Y != size[1] {
			t.Errorf("size %s", got)
		}
	}
	img, err := png.Decode(strings.NewReader(gradientPNG()))
	if err != nil {
		t.Fatal(err)
	}
	if r, g, b, _ := img.At(47, 31).RGBA(); r>>8 != 235 || g>>8 != 217 || b>>8 != 180 {
		t.Errorf("last pixel %d %d %d", r>>8, g>>8, b>>8)
	}
}

func TestPDF(t *testing.T) {
	doc := pdf("Title")
	offsets := regexp.MustCompile(`(\d{10}) 00000 n `).FindAllStringSubmatch(doc, -1)
	if len(offsets) != 5 {
		t.Fatalf("got %q", doc)
	}
	for i, found := range offsets {
		offset, err := strconv.Atoi(found[1])
		if err != nil || !strings.HasPrefix(doc[offset:], fmt.Sprintf("%d 0 obj\n", i+1)) {
			t.Errorf("object %d is not at %s", i+1, found[1])
		}
	}
	start := regexp.MustCompile(`startxref\n(\d+)\n%%EOF\n$`).FindStringSubmatch(doc)
	if start == nil {
		t.Fatalf("got %q", doc)
	}
	if offset, err := strconv.Atoi(start[1]); err != nil || !strings.HasPrefix(doc[offset:], "xref\n0 6\n") {
		t.Errorf("the table is not at %s", start[1])
	}
	stream := regexp.MustCompile(`(?s)/Length (\d+) >>\nstream\n(.*)endstream`).FindStringSubmatch(doc)
	if stream == nil || stream[1] != strconv.Itoa(len(stream[2])) || !strings.Contains(stream[2], "(Title)") {
		t.Errorf("stream %q", stream)
	}
}

func TestZIPBlob(t *testing.T) {
	blob := zipBlob(4096)
	if len(blob) != 4096 || !strings.HasPrefix(blob, "PK\x03\x04") || blob != zipBlob(4096) {
		t.Errorf("%d bytes, %q", len(blob), blob[:10])
	}
}
