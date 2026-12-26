package server

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/smtp"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/webui"
)

// checkRun is one run of Check: it writes the report, a line for each step.
type checkRun struct {
	out                io.Writer
	failures, warnings int
}

func (c *checkRun) ok(step string, started time.Time, format string, args ...any) {
	fmt.Fprintf(c.out, "  [ ok ] %s: %s (%d ms)\n", step, fmt.Sprintf(format, args...), time.Since(started).Milliseconds())
}

func (c *checkRun) warn(step, format string, args ...any) {
	c.warnings++
	fmt.Fprintf(c.out, "  [warn] %s: %s\n", step, fmt.Sprintf(format, args...))
}

func (c *checkRun) fail(step string, err error) {
	c.failures++
	e := apperr.From(err)
	detail := ""
	if e.Detail != "" {
		detail = " — " + e.Detail
	}
	fmt.Fprintf(c.out, "  [FAIL] %s: %s (%s)%s\n", step, e.Message, e.Kind, detail)
}

// ask calls a method of the engine as the interface does.
func ask[T any](ctx context.Context, client mailClient, method string, params map[string]any) (answer T, err error) {
	in, err := json.Marshal(params, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return answer, err
	}
	out, err := client.Dispatch(ctx, method, in)
	if err != nil {
		return answer, err
	}
	text, err := json.Marshal(out, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		return answer, err
	}
	return answer, json.Unmarshal(text, &answer)
}

func describe(e *model.Endpoint) string {
	if e == nil {
		return "off"
	}
	text := fmt.Sprintf("%s:%d %s", e.Host, e.Port, e.Security)
	if e.AcceptInvalidCerts {
		text += " (any certificate)"
	}
	return text
}

// Check runs the main operations of the webmail against the configured mail
// server with one account and writes a report to out; true when every step
// passed. It changes nothing that it does not undo: a temporary folder and a
// draft are created and removed, filters are only read, and mail is sent
// only when sendTo is not empty.
func Check(ctx context.Context, out io.Writer, config Config, address, password, sendTo string) bool {
	return check(ctx, out, config, address, password, sendTo, signIn)
}

func check(ctx context.Context, out io.Writer, config Config, address, password, sendTo string, signIn signInFunc) bool {
	c := &checkRun{out: out}
	email, err := config.normalizeLogin(address)
	if err != nil {
		fmt.Fprintf(out, "  [FAIL] address: %v\n", err)
		return false
	}
	account := config.accountFor(email)
	fmt.Fprintf(out, "LowMail %s check for %s\n", webui.Version(), email)
	fmt.Fprintf(out, "  IMAP  %s\n", describe(&account.IMAP))
	fmt.Fprintf(out, "  SMTP  %s\n", describe(&account.SMTP))
	fmt.Fprintf(out, "  Sieve %s\n", describe(account.Sieve))
	fmt.Fprintf(out, "  login name: %s\n\n", account.Username)

	data, err := store.Memory()
	if err != nil {
		c.fail("database", err)
		return false
	}
	defer data.Close()
	credentials := oauth.WithPassword(password)
	started := time.Now()
	client, err := signIn(ctx, service.Options{Account: account, Credentials: credentials, Store: data, Owner: email, PoolSize: 2})
	if err != nil {
		c.fail("IMAP sign-in", err)
		fmt.Fprintln(out, "\nStopped: nothing else can be checked without IMAP.")
		return false
	}
	defer client.Close()
	c.ok("IMAP sign-in", started, "accepted")
	capabilities := client.Info().Capabilities
	fmt.Fprintf(out, "         capabilities: %s\n", strings.Join(capabilities, " "))
	for _, wanted := range []string{"IDLE", "SORT", "UIDPLUS", "MOVE", "SPECIAL-USE"} {
		if !slices.Contains(capabilities, wanted) {
			c.warn("capabilities", "%s missing (LowMail works without it, more slowly or with fallbacks)", wanted)
		}
	}

	c.folders(ctx, client)
	c.reading(ctx, client)
	c.temporaryFolder(ctx, client)
	c.draft(ctx, client, email)
	if account.Sieve != nil {
		c.filters(ctx, client)
	}
	started = time.Now()
	if err := smtp.Test(ctx, &account, credentials); err != nil {
		c.fail("SMTP sign-in", err)
	} else {
		c.ok("SMTP sign-in", started, "accepted")
	}
	if sendTo != "" {
		c.send(ctx, client, sendTo)
	}

	if c.failures > 0 {
		fmt.Fprintf(out, "\n%d check(s) failed, %d warning(s). Run with LOWMAIL_LOG=debug for the protocol details.\n", c.failures, c.warnings)
		return false
	}
	fmt.Fprintf(out, "\nAll checks passed (%d warning(s)).\n", c.warnings)
	return true
}

// folders checks the list and the roles.
func (c *checkRun) folders(ctx context.Context, client mailClient) {
	started := time.Now()
	list, err := ask[[]model.Folder](ctx, client, "folders.list", map[string]any{"counts": true})
	if err != nil {
		c.fail("folders", err)
		return
	}
	var roles []string
	for _, f := range list {
		if f.Role != model.RoleNone {
			roles = append(roles, string(f.Role)+"="+f.DisplayPath)
		}
	}
	c.ok("folders", started, "%d folders; %s", len(list), strings.Join(roles, ", "))
	for _, role := range []model.FolderRole{model.RoleSent, model.RoleDrafts, model.RoleTrash, model.RoleJunk} {
		if !slices.ContainsFunc(list, func(f model.Folder) bool { return f.Role == role }) {
			c.warn("folders", "no %s folder found; LowMail creates it when first needed", role)
		}
	}
}

// reading checks the inbox list, its newest message with its conversation,
// searches, sorting and the quota.
func (c *checkRun) reading(ctx context.Context, client mailClient) {
	started := time.Now()
	page, err := ask[model.MessagePage](ctx, client, "messages.list", map[string]any{"folder": "INBOX", "limit": 50})
	if err != nil {
		c.fail("inbox list", err)
	} else {
		c.ok("inbox list", started, "%d messages, first %d loaded", page.Total, len(page.Items))
	}
	if len(page.Items) > 0 {
		c.newest(ctx, client, page.Items[0])
	} else {
		c.warn("inbox", "empty: reading and search were not checked")
	}

	started = time.Now()
	page, err = ask[model.MessagePage](ctx, client, "messages.list", map[string]any{
		"folder": "INBOX", "limit": 10, "sort": map[string]any{"field": "subject", "descending": false}, "filter": map[string]any{"unread": true},
	})
	if err != nil {
		c.fail("sort by subject, unread only", err)
	} else {
		c.ok("sort by subject, unread only", started, "%d message(s)", page.Total)
	}

	started = time.Now()
	quota, err := ask[*model.Quota](ctx, client, "quota.get", nil)
	switch {
	case err != nil:
		c.fail("quota", err)
	case quota == nil:
		c.ok("quota", started, "not reported by the server")
	default:
		c.ok("quota", started, "%d MB of %d MB", quota.Used>>20, quota.Limit>>20)
	}
}

func (c *checkRun) newest(ctx context.Context, client mailClient, m model.MessageSummary) {
	message := map[string]any{"folder": "INBOX", "uid": m.UID}
	started := time.Now()
	full, err := ask[struct {
		Subject       string  `json:"subject"`
		HTML          *string `json:"html"`
		RemoteContent bool    `json:"remoteContent"`
		Attachments   []struct {
			Inline bool `json:"inline"`
		} `json:"attachments"`
	}](ctx, client, "messages.get", message)
	if err != nil {
		c.fail("read newest message", err)
	} else {
		subject := []rune(full.Subject)
		attachments := 0
		for _, a := range full.Attachments {
			if !a.Inline {
				attachments++
			}
		}
		c.ok("read newest message", started, "\"%s\", %d attachment(s), html: %t, remote content blocked: %t",
			string(subject[:min(len(subject), 60)]), attachments, full.HTML != nil, full.RemoteContent)
	}

	started = time.Now()
	related, err := ask[[]model.MessageSummary](ctx, client, "messages.thread", message)
	if err != nil {
		c.fail("conversation", err)
	} else {
		c.ok("conversation", started, "%d related message(s)", len(related))
	}

	// Search with a word of its subject, in the folder and everywhere.
	word := "e"
	for w := range strings.FieldsSeq(m.Subject) {
		if utf8.RuneCountInString(w) > 3 {
			word = w
			break
		}
	}
	started = time.Now()
	found, err := ask[model.MessagePage](ctx, client, "messages.list", map[string]any{
		"folder": "INBOX", "limit": 10, "filter": map[string]any{"text": word, "scope": "everything"},
	})
	if err != nil {
		c.fail("search", err)
	} else {
		c.ok("search", started, "\"%s\": %d result(s)", word, found.Total)
	}
	started = time.Now()
	everywhere, err := ask[[]model.MessageSummary](ctx, client, "messages.searchAll", map[string]any{"filter": map[string]any{"text": word}})
	if err != nil {
		c.fail("search in every folder", err)
	} else {
		c.ok("search in every folder", started, "%d result(s)", len(everywhere))
	}
}

// temporaryFolder creates, renames and deletes a folder.
func (c *checkRun) temporaryFolder(ctx context.Context, client mailClient) {
	type folder struct {
		Path string `json:"path"`
	}
	name := fmt.Sprintf("LowMail check %d", rand.N(1<<16))
	started := time.Now()
	created, err := ask[folder](ctx, client, "folders.create", map[string]any{"name": name})
	if err != nil {
		c.fail("folder create", err)
		return
	}
	renamed, err := ask[folder](ctx, client, "folders.rename", map[string]any{"path": created.Path, "name": name + " renamed"})
	if err != nil {
		c.fail("folder rename", err)
		client.Dispatch(ctx, "folders.delete", mustJSON(created))
		return
	}
	if _, err := client.Dispatch(ctx, "folders.delete", mustJSON(renamed)); err != nil {
		c.fail("folder delete (remove the test folder by hand)", err)
		return
	}
	c.ok("folder create/rename/delete", started, "\"%s\"", name)
}

func mustJSON(v any) jsontext.Value {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// draft saves, reopens and discards a draft.
func (c *checkRun) draft(ctx context.Context, client mailClient, email string) {
	started := time.Now()
	d, err := ask[model.Draft](ctx, client, "compose.prepare", map[string]any{"mode": "new"})
	if err != nil {
		c.fail("draft", err)
		return
	}
	d.To = []model.Address{{Email: email}}
	d.Subject = "LowMail check draft (removed automatically)"
	d.HTML = new("<p>Draft written by <b>lowmail check</b>.</p>")
	saved, err := ask[model.Draft](ctx, client, "compose.saveDraft", map[string]any{"draft": d})
	if err != nil {
		c.fail("draft save", err)
		return
	}
	if saved.DraftRef == nil {
		c.warn("draft", "saved, but the server did not say where (no UIDPLUS and not found by Message-ID)")
		return
	}
	reopened, err := ask[model.Draft](ctx, client, "compose.prepare", map[string]any{"mode": "draft", "source": saved.DraftRef})
	discard := func() error {
		_, err := client.Dispatch(ctx, "compose.discardDraft", mustJSON(saved.DraftRef))
		return err
	}
	switch {
	case err != nil:
		c.fail("draft reopen", err)
		discard()
	case reopened.Subject != saved.Subject:
		c.warn("draft", "reopened draft differs")
		discard()
	default:
		if err := discard(); err != nil {
			c.fail("draft discard (delete the test draft by hand)", err)
			return
		}
		c.ok("draft save/reopen/discard", started, "in %s", saved.DraftRef.Folder)
	}
}

// filters are only read.
func (c *checkRun) filters(ctx context.Context, client mailClient) {
	started := time.Now()
	state, err := ask[struct {
		Filters struct {
			Rules    []jsontext.Value `json:"rules"`
			Vacation struct {
				Enabled bool `json:"enabled"`
			} `json:"vacation"`
		} `json:"filters"`
		ForeignScript *string `json:"foreignScript"`
	}](ctx, client, "filters.get", nil)
	if err != nil {
		c.fail("filters (ManageSieve; set LOWMAIL_SIEVE=false if the server has none)", err)
		return
	}
	vacation, script := "off", "none"
	if state.Filters.Vacation.Enabled {
		vacation = "on"
	}
	if state.ForeignScript != nil {
		script = *state.ForeignScript
	}
	c.ok("filters (ManageSieve)", started, "%d LowMail rule(s), vacation %s, other active script: %s", len(state.Filters.Rules), vacation, script)
}

// send sends a real message.
func (c *checkRun) send(ctx context.Context, client mailClient, to string) {
	started := time.Now()
	d, err := ask[model.Draft](ctx, client, "compose.prepare", map[string]any{"mode": "new"})
	if err != nil {
		c.fail("send", err)
		return
	}
	d.To = []model.Address{{Email: to}}
	d.Subject = "LowMail check " + time.Now().UTC().Format("2006-01-02 15:04:05 UTC")
	d.HTML = new("<p>Test message sent by <b>lowmail check</b>. Acentuação: ação, café, você.</p>")
	sent, err := ask[model.SendResult](ctx, client, "compose.send", map[string]any{"draft": d, "saveCopy": true})
	switch {
	case err != nil:
		c.fail("send", err)
	case !sent.Saved:
		c.warn("send", "sent to %s, but no copy in Sent: %s", to, strings.Join(sent.Warnings, "; "))
	default:
		c.ok("send", started, "to %s, copy saved in Sent", to)
	}
}
