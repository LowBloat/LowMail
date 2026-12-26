// Package seed fills the mailboxes of the test server with the demo mail:
// folders and almost 100 messages in Portuguese and English, always the same and
// with dates relative to the start of the server.
package seed

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	"github.com/LowBloat/LowMail/internal/testserver/mailstore"
	"github.com/LowBloat/LowMail/internal/testserver/wire"
)

var (
	seen          = []string{`\Seen`}
	flagged       = []string{`\Seen`, `\Flagged`}
	unreadFlagged = []string{`\Flagged`}
	answered      = []string{`\Seen`, `\Answered`}
	forwarded     = []string{`\Seen`, `$Forwarded`}
	draft         = []string{`\Seen`, `\Draft`}
	junk          = []string{`$Junk`}
)

// message is a message of the demo.
type message struct {
	mailbox string // INBOX when empty.
	// It arrived this many days and minutes before the start.
	days, mins int
	from       string
	to         string // The owner of the mailbox when empty.
	subject    string
	id         string
	extra      string // More header fields.
	flags      []string
	body       string // Everything from the field Content-Type on.
}

func (m message) age() time.Duration {
	return time.Duration(m.days)*24*time.Hour + time.Duration(m.mins)*time.Minute
}

// owner is the user that gets the messages, and the time of the start.
type owner struct {
	now         time.Time
	email, name string
	addr        string // Both, for a header field.
}

func newOwner(email string, now time.Time) owner {
	email = wire.Lower(email)
	name, _, _ := strings.Cut(email, "@")
	if name == "" {
		name = "User"
	}
	_, first := utf8.DecodeRuneInString(name)
	name = cases.Upper(language.Und).String(name[:first]) + name[first:]
	return owner{now: now, email: email, name: name, addr: addr(name, email)}
}

// Seed gives the first user the whole demo mailbox and the others a few
// messages each.
func Seed(store *mailstore.Store, users []mailstore.User, now time.Time) {
	now = now.In(time.FixedZone("", -3*60*60))
	state := store.Lock()
	defer store.Unlock()
	for i, user := range users {
		o := newOwner(user.Email, now)
		messages := o.fewMessages()
		if i == 0 {
			for _, folder := range []string{"Projetos", "Projetos/Relat&APM-rios", "Projetos/Clientes"} {
				// It can only exist, when a user is listed twice.
				_ = state.CreateMailbox(o.email, folder, "")
			}
			messages = o.demo()
		}
		slices.SortStableFunc(messages, func(a, b message) int { return cmp.Compare(b.age(), a.age()) })
		for _, m := range messages {
			mailbox := state.Mailbox(o.email, cmp.Or(m.mailbox, "INBOX"))
			date := now.Add(-m.age())
			mailbox.Append(mailstore.NewMessageData(o.raw(m, date)), m.flags, date)
			mailbox.Messages[len(mailbox.Messages)-1].Recent = false
		}
	}
}

func (o owner) raw(m message, date time.Time) []byte {
	return []byte("Date: " + date.Format("Mon, 2 Jan 2006 15:04:05 -0700") + "\r\n" +
		"From: " + m.from + "\r\n" +
		"To: " + cmp.Or(m.to, o.addr) + "\r\n" +
		subjectField(m.subject) +
		"Message-ID: <" + m.id + ">\r\n" +
		m.extra +
		"MIME-Version: 1.0\r\n" +
		m.body)
}

// demo is the demo mailbox. Messages of the same time stay in this order.
func (o owner) demo() []message {
	return slices.Concat(
		plainMessages(),
		alternatives(),
		newsletters(),
		withAttachments(),
		o.thread(),
		encodings(),
		specialHeaders(),
		o.otherFolders(),
		trustSignals(),
		o.invitations(),
		openPGP(),
	)
}

// fewMessages are for the users who do not get the demo mailbox.
func (o owner) fewMessages() []message {
	return []message{
		{
			days: 1, mins: 30, from: addr("Alice", "alice@lowmail.test"),
			id:      "welcome." + o.email + "@lowmail.test",
			subject: "Bem-vindo ao LowMail",
			body:    textQP("Olá!\n\nSua conta de testes está pronta. Responda este e-mail se precisar de algo.\n\nAbraços,\nAlice\n"),
		},
		{
			days: 3, mins: 200, from: addr("Carlos Pereira", "carlos@acme.com.br"),
			id:      "meeting." + o.email + "@acme.com.br",
			subject: "Reunião amanhã às 10h",
			flags:   seen,
			body:    textQP("Oi,\n\nConfirmando nossa reunião amanhã às 10h na sala 3.\n\nCarlos\n"),
		},
		{
			days: 8, mins: 15, from: addr("Notion", "notify@notion.example"),
			id:      "digest." + o.email + "@notion.example",
			subject: "Your weekly digest",
			flags:   seen,
			body: multipart("alternative", "bob-alt-1",
				text8Bit("Here is what happened in your workspace this week.\n- 3 pages edited\n- 2 comments\n"),
				html("<html><body><h2>Your weekly digest</h2><ul><li>3 pages edited</li><li>2 comments</li></ul></body></html>"),
			),
		},
	}
}
