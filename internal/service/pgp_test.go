package service

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/pgp"
	"github.com/LowBloat/LowMail/internal/store"
	"github.com/LowBloat/LowMail/internal/testserver/pgpdemo"
)

const (
	pgpPassphrase = "correct horse battery"
	// secretWord is only in encrypted bodies, and plainWord only in others.
	secretWord = "zanzibarquokka"
	plainWord  = "ordinaryplatypus"
)

// pgpGenerate makes a key for the client's own address, and returns its
// fingerprint.
func pgpGenerate(t *testing.T, c *Client) string {
	t.Helper()
	key := rpc[ownKeyInfo](t, c, "pgp.generate", fmt.Sprintf(`{"email":%q,"name":%q,"passphrase":%q}`, c.Account().Email, c.Account().Name, pgpPassphrase))
	if !key.Unlocked || key.Email != c.Account().Email {
		t.Fatalf("new key %+v", key)
	}
	return key.Fingerprint
}

// pgpGive imports the public key of one account into another.
func pgpGive(t *testing.T, from *Client, fingerprint string, to *Client) {
	t.Helper()
	exported := rpc[struct {
		Filename string `json:"filename"`
		Armored  string `json:"armored"`
	}](t, from, "pgp.exportPublic", fmt.Sprintf(`{"fingerprint":%q}`, strings.ToLower(fingerprint)))
	if want := from.Account().Email + "-" + fingerprint[len(fingerprint)-8:] + ".asc"; exported.Filename != want {
		t.Errorf("file name %q, want %q", exported.Filename, want)
	}
	if !strings.Contains(exported.Armored, "BEGIN PGP PUBLIC KEY BLOCK") || strings.Contains(exported.Armored, "PRIVATE") {
		t.Fatalf("exported %s", exported.Armored)
	}
	if kept := pgpImport(t, to, exported.Armored); len(kept) != 1 || kept[0].Source != "import" || kept[0].Email != from.Account().Email {
		t.Fatalf("imported %+v", kept)
	}
}

func pgpImport(t *testing.T, c *Client, armored string) []publicKeyInfo {
	t.Helper()
	return rpc[[]publicKeyInfo](t, c, "pgp.importPublic", fmt.Sprintf(`{"armored":%q}`, armored))
}

func pgpDraft(from, to, subject string, choice model.DraftPGP) model.Draft {
	word := plainWord
	if choice.Encrypt {
		word = secretWord
	}
	return model.Draft{
		From: &model.Address{Email: from}, To: []model.Address{{Email: to}}, Subject: subject,
		Text: "The " + word + " meets at noon.\n", PGP: choice,
	}
}

func pgpSend(t *testing.T, c *Client, draft model.Draft) {
	t.Helper()
	if sent := must(c.send(t.Context(), draft, true))(t); !sent.Saved {
		t.Fatalf("no copy in Sent: %+v", sent)
	}
}

// pgpNewest is the UID of the newest message with a subject.
func pgpNewest(t *testing.T, c *Client, folder, subject string) uint32 {
	t.Helper()
	page := must(c.list(t.Context(), listQuery{folder: folder, limit: 200, sort: model.DefaultSort(), filter: &model.Filter{}}))(t)
	for _, m := range page.Items {
		if m.Subject == subject {
			return m.UID
		}
	}
	t.Fatalf("no %q in %s", subject, folder)
	return 0
}

// pgpRead opens a message as the reading pane does.
func pgpRead(t *testing.T, c *Client, folder string, uid uint32) *model.Message {
	t.Helper()
	return must(c.message(t.Context(), folder, uid, reading{decrypt: true}))(t)
}

// pgpState sums up what OpenPGP said of a message: decryption and signature.
func pgpState(m *model.Message) string {
	if m.PGP == nil {
		return "none"
	}
	state := ""
	if m.PGP.Decryption != nil {
		state = string(*m.PGP.Decryption)
	}
	if m.PGP.Signature != nil {
		state += "+" + string(m.PGP.Signature.State)
	}
	return state
}

func pgpDetail(t *testing.T, err error, detail string) {
	t.Helper()
	if e := apperr.From(err); err == nil || e.Kind != apperr.Invalid || e.Detail != detail {
		t.Errorf("error %v, want one with %s", err, detail)
	}
}

func TestPGPEncryptedMailIsNeverKeptInTheClear(t *testing.T) {
	server := startServer(t)
	dir := t.TempDir()
	a := open(t, options(t, server, alice, withCopy(dir)))
	b := open(t, options(t, server, bob))
	aliceKey, bobKey := pgpGenerate(t, a), pgpGenerate(t, b)
	pgpGive(t, a, aliceKey, b)
	pgpGive(t, b, bobKey, a)

	// Who can get encrypted mail.
	ready := rpc[pgpReadiness](t, b, "pgp.recipients", `{"from":"bob@lowmail.test","emails":["alice@lowmail.test","carol@example.com"]}`)
	if !ready.OwnKey || !ready.Unlocked || model.Str(ready.Fingerprint) != bobKey || !slices.Equal(ready.Missing, []string{"carol@example.com"}) {
		t.Errorf("readiness %+v", ready)
	}
	both := model.DraftPGP{Sign: true, Encrypt: true}
	toCarol := pgpDraft(bob, "carol@example.com", "Nope", both)
	_, err := b.send(t.Context(), toCarol, true)
	pgpDetail(t, err, "pgp-missing-keys")
	wantError(t, err, apperr.Invalid, "There is no OpenPGP key for: carol@example.com")
	_, err = b.sendLater(toCarol, true, 1<<62)
	pgpDetail(t, err, "pgp-missing-keys")

	// Bob sends Alice a signed and encrypted message.
	pgpSend(t, b, pgpDraft(bob, alice, "Secret plans", both))
	if out := server.Outbound(); len(out) > 0 {
		t.Errorf("%d messages left the server", len(out))
	}
	// Bob's own copy in Sent is encrypted too, and he can read it.
	sent := pgpNewest(t, b, "Sent", "Secret plans")
	raw := string(must(b.raw(t.Context(), "Sent", sent))(t))
	if !strings.Contains(raw, "multipart/encrypted") || strings.Contains(raw, secretWord) || !strings.Contains(raw, "Autocrypt: addr=bob@lowmail.test;") {
		t.Errorf("in Sent:\n%s", raw)
	}
	if m := pgpRead(t, b, "Sent", sent); pgpState(m) != "decrypted+verified" || !strings.Contains(model.Str(m.Text), secretWord) {
		t.Errorf("Sent reads as %s %q", pgpState(m), model.Str(m.Text))
	}

	// Locked: Alice sees that it is encrypted, not what it says.
	rpc[pgpStatus](t, a, "pgp.lock", `{}`)
	uid := pgpNewest(t, a, "INBOX", "Secret plans")
	locked := pgpRead(t, a, "INBOX", uid)
	if pgpState(locked) != "locked" || !locked.PGP.Encrypted || !slices.Equal(locked.PGP.Keys, []string{aliceKey}) || locked.Text != nil || locked.HTML != nil {
		t.Errorf("locked: %+v, text %q", locked.PGP, model.Str(locked.Text))
	}
	reply := fmt.Sprintf(`{"mode":"reply","source":{"folder":"INBOX","uid":%d}}`, uid)
	pgpDetail(t, rpcError(t, a, "compose.prepare", reply), "pgp-locked")

	// A wrong passphrase, then the right one.
	pgpDetail(t, rpcError(t, a, "pgp.unlock", `{"passphrase":"not the passphrase"}`), "pgp-wrong-passphrase")
	if status := rpc[pgpStatus](t, a, "pgp.unlock", fmt.Sprintf(`{"passphrase":%q}`, pgpPassphrase)); len(status.Keys) != 1 || !status.Keys[0].Unlocked {
		t.Errorf("status %+v", status)
	}
	clear := pgpRead(t, a, "INBOX", uid)
	if pgpState(clear) != "decrypted+verified" || model.Str(clear.PGP.Signature.Fingerprint) != bobKey {
		t.Errorf("unlocked: %s, signed by %q", pgpState(clear), model.Str(clear.PGP.Signature.Fingerprint))
	}
	if !strings.Contains(model.Str(clear.Text), secretWord) || !strings.Contains(model.Str(clear.HTML), secretWord) {
		t.Errorf("text %q, HTML %q", model.Str(clear.Text), model.Str(clear.HTML))
	}
	if clear.Subject != "Secret plans" || clear.UID != uid || clear.Folder != "INBOX" || clear.Size != locked.Size {
		t.Errorf("the summary changed: %+v", clear.MessageSummary)
	}

	// What the engine reads for itself (assistant, receipts) stays closed.
	if m := must(a.message(t.Context(), "INBOX", uid, reading{}))(t); m.Text != nil || m.HTML != nil || m.PGP == nil || !m.PGP.Encrypted || m.PGP.Decryption != nil {
		t.Errorf("read for the engine: %+v, text %q", m.PGP, model.Str(m.Text))
	}

	// The answer to an encrypted message starts encrypted.
	if draft := rpc[model.Draft](t, a, "compose.prepare", reply); !draft.PGP.Encrypt || !strings.Contains(draft.Text+model.Str(draft.HTML), secretWord) {
		t.Errorf("reply %+v, %q", draft.PGP, draft.Text+model.Str(draft.HTML))
	}

	// The local copy keeps it as received, and does not index it. A plain
	// message read the same way is indexed.
	pgpSend(t, b, pgpDraft(bob, alice, "Plain plans", model.DraftPGP{}))
	plain := pgpNewest(t, a, "INBOX", "Plain plans")
	pgpRead(t, a, "INBOX", plain)
	local := a.local()
	if local == nil || local.HasText("INBOX", uid) || !local.HasText("INBOX", plain) {
		t.Error("the copy has the text of the wrong messages")
	}
	if found, _ := a.searchCopy(&model.Filter{Text: secretWord, Scope: model.ScopeBody}, 50); len(found) > 0 {
		t.Errorf("found the encrypted message by its text: %+v", found)
	}
	found, _ := a.searchCopy(&model.Filter{Text: plainWord, Scope: model.ScopeBody}, 50)
	if len(found) != 1 || found[0].UID != plain {
		t.Errorf("found %+v", found)
	}
	a.Close()
	var kept []byte
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			kept = append(kept, b...)
		}
		return err
	})
	if !bytes.Contains(kept, []byte(plainWord)) || bytes.Contains(kept, []byte(secretWord)) {
		t.Error("the files of the copy have the text of the wrong messages")
	}
}

func TestPGPSignedMailAndAutocrypt(t *testing.T) {
	server := startServer(t)
	a, b := open(t, options(t, server, alice)), open(t, options(t, server, bob))
	key := pgpGenerate(t, a)
	signed := model.DraftPGP{Sign: true}

	// No keys were exchanged: Bob learns Alice's from the Autocrypt header of
	// her message, and checks the message with it.
	pgpSend(t, a, pgpDraft(alice, bob, "Signed hello", signed))
	uid := pgpNewest(t, b, "INBOX", "Signed hello")
	raw := string(must(b.raw(t.Context(), "INBOX", uid))(t))
	if !strings.Contains(raw, "multipart/signed") || !strings.Contains(raw, "application/pgp-signature") {
		t.Errorf("not signed:\n%s", raw)
	}
	m := pgpRead(t, b, "INBOX", uid)
	if pgpState(m) != "+verified" || m.PGP.Encrypted || model.Str(m.PGP.Signature.Source) != "autocrypt" || model.Str(m.PGP.Signature.Fingerprint) != key {
		t.Errorf("%s: %+v", pgpState(m), m.PGP)
	}
	if len(m.Attachments) > 0 || m.HasAttachments || !strings.Contains(model.Str(m.Text), plainWord) {
		t.Errorf("attachments %+v, text %q", m.Attachments, model.Str(m.Text))
	}
	keys := rpc[[]publicKeyInfo](t, b, "pgp.publicKeys", `{}`)
	if len(keys) != 1 || keys[0].Email != alice || keys[0].Source != "autocrypt" || !keys[0].CanEncrypt || keys[0].UserID != "Alice <alice@lowmail.test>" {
		t.Errorf("collected %+v", keys)
	}

	// Bob could encrypt to Alice now, if he had a key himself.
	if ready := b.pgpReadiness(bob, []string{alice}); ready.OwnKey || ready.Fingerprint != nil || len(ready.Missing) > 0 {
		t.Errorf("readiness %+v", ready)
	}
	_, err := b.send(t.Context(), pgpDraft(bob, alice, "No key", signed), true)
	wantError(t, err, apperr.Invalid, "There is no OpenPGP key for bob@lowmail.test. Create or import one in Settings.")

	// An Autocrypt header never takes the place of a key that Bob imported.
	other := must(pgp.Generate("Impostor", alice, pgpPassphrase))(t)
	pgpImport(t, b, must(other.Public().Armor())(t))
	pgpSend(t, a, pgpDraft(alice, bob, "Signed again", signed))
	if m := pgpRead(t, b, "INBOX", pgpNewest(t, b, "INBOX", "Signed again")); pgpState(m) != "+unknownKey" {
		t.Errorf("signed with a key Bob does not have: %s", pgpState(m))
	}
	if keys := rpc[[]publicKeyInfo](t, b, "pgp.publicKeys", `{}`); len(keys) != 1 || keys[0].Source != "import" || keys[0].Fingerprint != other.Public().Fingerprint() {
		t.Errorf("keys %+v", keys)
	}

	// Locking and settings.
	if status := rpc[pgpStatus](t, a, "pgp.lock", fmt.Sprintf(`{"fingerprint":%q}`, key)); status.Keys[0].Unlocked {
		t.Error("still unlocked")
	}
	draft := pgpDraft(alice, bob, "Locked", signed)
	_, err = a.send(t.Context(), draft, true)
	pgpDetail(t, err, "pgp-locked")
	wantError(t, err, apperr.Invalid, "Unlock the OpenPGP key of alice@lowmail.test first.")
	_, err = a.sendLater(draft, true, nowMS()+60_000)
	pgpDetail(t, err, "pgp-locked")
	status := rpc[pgpStatus](t, a, "pgp.saveSettings", `{"settings":{"signAll":true,"autoLockMinutes":99999}}`)
	if want := (pgp.Settings{SignAll: true, Autocrypt: true, AutoLockMinutes: 24 * 60}); status.Settings != want {
		t.Errorf("settings %+v", status.Settings)
	}
	if fresh := rpc[model.Draft](t, a, "compose.prepare", `{"mode":"new"}`); !fresh.PGP.Sign || fresh.PGP.Encrypt {
		t.Errorf("a new message starts with %+v", fresh.PGP)
	}
	later := must(json.Marshal(map[string]any{"draft": draft, "sendAt": nowMS() + 3_600_000}))(t)
	pgpDetail(t, rpcError(t, a, "scheduled.create", string(later)), "pgp-scheduled")

	// The public key as an attachment.
	upload := rpc[model.Upload](t, a, "pgp.attachPublicKey", `{"email":"alice@lowmail.test"}`)
	if upload.ContentType != "application/pgp-keys" || upload.Filename != "OpenPGP_0x"+key[len(key)-16:]+".asc" || upload.Size == 0 {
		t.Errorf("upload %+v", upload)
	}
	wantError(t, rpcError(t, b, "pgp.attachPublicKey", `{"email":"bob@lowmail.test"}`), apperr.NotFound, "There is no OpenPGP key for bob@lowmail.test.")
}

func TestPGPDemoMail(t *testing.T) {
	c, _ := signIn(t)
	secret := func(passphrase string) string {
		return fmt.Sprintf(`{"armored":%q,"passphrase":%q}`, pgpdemo.AliceSecretKey, passphrase)
	}
	wantError(t, rpcError(t, c, "pgp.importSecret", secret("wrong passphrase")), apperr.Auth, "Wrong passphrase.")
	if status := rpc[pgpStatus](t, c, "pgp.status", `{}`); len(status.Keys) > 0 {
		t.Errorf("kept with a wrong passphrase: %+v", status.Keys)
	}
	if key := rpc[ownKeyInfo](t, c, "pgp.importSecret", secret(pgpdemo.Passphrase)); !key.Unlocked || key.Email != alice {
		t.Errorf("imported %+v", key)
	}
	read := func(subject string) *model.Message {
		t.Helper()
		return pgpRead(t, c, "INBOX", pgpNewest(t, c, "INBOX", subject))
	}

	plan := read("Plano do projeto Aurora (criptografado)")
	if pgpState(plan) != "decrypted+verified" || model.Str(plan.PGP.Signature.Source) != "autocrypt" || !strings.Contains(model.Str(plan.Text), "projeto Aurora") {
		t.Errorf("%s %+v, %q", pgpState(plan), plan.PGP.Signature, model.Str(plan.Text))
	}
	if len(plan.Attachments) != 1 || plan.Attachments[0].Filename != "orcamento-aurora.csv" || !plan.HasAttachments {
		t.Fatalf("attachments %+v", plan.Attachments)
	}
	if file := must(c.attachment(t.Context(), "INBOX", plan.UID, plan.Attachments[0].Part))(t); !strings.Contains(string(file.Data), "protótipo;12000") {
		t.Errorf("attachment %q", file.Data)
	}
	if m := read("Notas da reunião (assinada)"); pgpState(m) != "+verified" || !strings.Contains(model.Str(m.Text), "Deploy na quinta") {
		t.Errorf("signed: %s %q", pgpState(m), model.Str(m.Text))
	}
	if m := read("Notas da reunião (alterada)"); pgpState(m) != "+bad" {
		t.Errorf("tampered: %s", pgpState(m))
	}
	inline := read("Senha do Wi-Fi (PGP inline)")
	if pgpState(inline) != "decrypted+verified" || !inline.PGP.Inline || !strings.Contains(model.Str(inline.Text), "aurora-2026") || !strings.Contains(model.Str(inline.HTML), "aurora-2026") {
		t.Errorf("inline: %s %q", pgpState(inline), model.Str(inline.Text))
	}
	// Answers quote the block decrypted.
	if draft := rpc[model.Draft](t, c, "compose.prepare", fmt.Sprintf(`{"mode":"reply","source":{"folder":"INBOX","uid":%d}}`, inline.UID)); !strings.Contains(draft.Text+model.Str(draft.HTML), "aurora-2026") || !draft.PGP.Encrypt {
		t.Errorf("answer %+v %q", draft.PGP, draft.Text+model.Str(draft.HTML))
	}

	withKey := read("Minha chave pública OpenPGP")
	imported := rpc[[]publicKeyInfo](t, c, "pgp.importAttachment", fmt.Sprintf(`{"folder":"INBOX","uid":%d,"part":%q}`, withKey.UID, withKey.Attachments[0].Part))
	if len(imported) != 1 || imported[0].Email != bob || imported[0].Source != "attachment" {
		t.Errorf("imported %+v", imported)
	}

	// Locked again, the encrypted messages keep their secrets.
	rpc[pgpStatus](t, c, "pgp.lock", `null`)
	if m := read("Plano do projeto Aurora (criptografado)"); pgpState(m) != "locked" || m.Text != nil || len(m.Attachments) > 0 || m.HasAttachments {
		t.Errorf("locked: %s, %d attachments", pgpState(m), len(m.Attachments))
	}
	if m := read("Senha do Wi-Fi (PGP inline)"); pgpState(m) != "locked" || m.Text != nil || m.HTML != nil {
		t.Errorf("locked: %s %q", pgpState(m), model.Str(m.Text))
	}
	_, err := c.attachment(t.Context(), "INBOX", plan.UID, plan.Attachments[0].Part)
	pgpDetail(t, err, "pgp-locked")
	wantError(t, err, apperr.Invalid, "Unlock your OpenPGP key to open this message.")
	key := rpc[pgpStatus](t, c, "pgp.status", `{}`).Keys[0].Fingerprint
	if status := rpc[pgpStatus](t, c, "pgp.deleteSecret", fmt.Sprintf(`{"fingerprint":%q}`, key)); len(status.Keys) > 0 {
		t.Errorf("still there: %+v", status.Keys)
	}
	wantError(t, rpcError(t, c, "pgp.deleteSecret", fmt.Sprintf(`{"fingerprint":%q}`, key)), apperr.NotFound, "The key no longer exists.")
	_, err = c.attachment(t.Context(), "INBOX", plan.UID, plan.Attachments[0].Part)
	wantError(t, err, apperr.Invalid, "This message is encrypted for a key you do not have.")
}

// pgpMail builds a message and protects it with the keys a client has.
func pgpMail(t *testing.T, p pgp.Protection, body string, fields ...string) []byte {
	t.Helper()
	raw := "From: Alice <alice@lowmail.test>\r\nTo: Bob <bob@lowmail.test>\r\nSubject: Plans\r\nDate: Mon, 7 Dec 2026 10:00:00 +0000\r\n" +
		"MIME-Version: 1.0\r\n" + strings.Join(fields, "") + "\r\n" + body
	return must(pgp.Protect([]byte(raw), p))(t)
}

// pgpOpen reads raw as the reading pane does, without a server.
func pgpOpen(t *testing.T, c *Client, raw []byte) *model.Message {
	t.Helper()
	m := must(message.Parse(raw, "INBOX", 1, model.Flags{Seen: true}, message.ReadOptions{}))(t)
	return must(c.readProtected(raw, m, message.ReadOptions{}))(t)
}

func TestPGPAttachmentsTravelInsideTheEncryptedPart(t *testing.T) {
	c, _ := signIn(t)
	pgpGenerate(t, c)
	mine := c.ownKeys()[0].Public()
	raw := pgpMail(t, pgp.Protection{EncryptTo: []*pgp.PublicKey{mine}},
		"--b1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nSee attached.\r\n"+
			"--b1\r\nContent-Type: application/octet-stream; name=\""+secretWord+".bin\"\r\n"+
			"Content-Disposition: attachment; filename=\""+secretWord+".bin\"\r\nContent-Transfer-Encoding: base64\r\n\r\nAAECAw==\r\n--b1--\r\n",
		"Content-Type: multipart/mixed; boundary=\"b1\"\r\n")
	if bytes.Contains(raw, []byte(secretWord)) {
		t.Error("the file name can be read")
	}
	m := pgpOpen(t, c, raw)
	if pgpState(m) != "decrypted" || len(m.Attachments) != 1 || m.Attachments[0].Filename != secretWord+".bin" || !strings.Contains(model.Str(m.Text), "See attached.") {
		t.Errorf("%s, %+v, %q", pgpState(m), m.Attachments, model.Str(m.Text))
	}
	if !m.Flags.Seen || m.Size != uint32(len(raw)) || m.Subject != "Plans" {
		t.Errorf("summary %+v", m.MessageSummary)
	}
}

func TestPGPInlineBlocks(t *testing.T) {
	c, _ := signIn(t)
	raw := func(text string) []byte {
		return []byte("From: bob@lowmail.test\r\nTo: alice@lowmail.test\r\nSubject: x\r\n\r\nHi,\n" + text + "\nBye <b>\n")
	}
	// Without the key: no text, and the attachments of a message like this
	// are readable, so they stay.
	m := pgpOpen(t, c, raw(pgpdemo.Inline))
	if pgpState(m) != "noKey" || !m.PGP.Inline || m.Text != nil || m.HTML != nil {
		t.Errorf("%s %q", pgpState(m), model.Str(m.Text))
	}
	if m = must(message.Parse(raw(pgpdemo.Inline), "INBOX", 1, model.Flags{}, message.ReadOptions{}))(t); m.Text == nil {
		t.Fatal("no text to hide")
	}
	hideEncrypted(raw(pgpdemo.Inline), m)
	if m.Text != nil || m.HTML != nil || m.PGP == nil || !m.PGP.Encrypted || !m.PGP.Inline {
		t.Errorf("hidden: %+v %q", m.PGP, model.Str(m.Text))
	}
	plain := must(message.Parse(raw("nothing"), "INBOX", 1, model.Flags{}, message.ReadOptions{}))(t)
	hideEncrypted(raw("nothing"), plain)
	if plain.PGP != nil || plain.Text == nil {
		t.Error("a plain message was hidden")
	}

	must(c.importSecret(pgpdemo.AliceSecretKey, pgpdemo.Passphrase))(t)
	m = pgpOpen(t, c, raw(pgpdemo.Inline))
	if text := model.Str(m.Text); pgpState(m) != "decrypted+unknownKey" || !strings.HasPrefix(text, "Hi,") || !strings.Contains(text, "aurora-2026") || !strings.Contains(text, "Bye <b>") || strings.Contains(text, "BEGIN PGP") {
		t.Errorf("%s %q", pgpState(m), text)
	}
	if html := model.Str(m.HTML); !strings.Contains(html, "Bye &lt;b&gt;") {
		t.Errorf("HTML %q", html)
	}
}

func TestPGPOutgoing(t *testing.T) {
	c, _ := signIn(t)
	raw := []byte("From: alice@lowmail.test\r\nSubject: x\r\nContent-Type: text/plain\r\n\r\nThe " + secretWord + ".\r\n")
	from := model.Address{Email: alice}
	make := func(d model.Draft, purpose pgp.Purpose) string {
		t.Helper()
		return string(must(c.pgpOutgoing(&d, from, raw, purpose))(t))
	}
	if got := make(model.Draft{}, pgp.PurposeSend); got != string(raw) {
		t.Errorf("changed without a key: %q", got)
	}
	_, err := c.pgpOutgoing(&model.Draft{PGP: model.DraftPGP{Encrypt: true}}, from, raw, pgp.PurposeDraft)
	wantError(t, err, apperr.Invalid, "There is no OpenPGP key for alice@lowmail.test.")

	pgpGenerate(t, c)
	// With a key every message sent has the Autocrypt header, drafts do not.
	for purpose, want := range map[pgp.Purpose]bool{pgp.PurposeSend: true, pgp.PurposeSentCopy: true, pgp.PurposeDraft: false} {
		got := make(model.Draft{}, purpose)
		if strings.HasPrefix(got, "Autocrypt: addr=alice@lowmail.test; keydata=") != want || !strings.HasSuffix(got, string(raw)) {
			t.Errorf("purpose %d: %q", purpose, got)
		}
	}
	must(0, c.store.SetValue(alice, pgpKey, pgp.Settings{PreferEncrypt: true}))(t)
	if got := make(model.Draft{}, pgp.PurposeSend); got != string(raw) {
		t.Errorf("a header with Autocrypt off: %q", got)
	}
	must(0, c.store.SetValue(alice, pgpKey, pgp.Settings{Autocrypt: true, PreferEncrypt: true}))(t)
	if got := make(model.Draft{}, pgp.PurposeSend); !strings.HasPrefix(got, "Autocrypt: addr=alice@lowmail.test; prefer-encrypt=mutual; keydata=") {
		t.Errorf("header %q", got)
	}

	// Drafts are encrypted to the sender only and not signed, also with a
	// locked key and before every recipient has one.
	c.keyring.LockAll()
	both := model.DraftPGP{Sign: true, Encrypt: true}
	draft := model.Draft{To: []model.Address{{Email: "carol@example.com"}}, Bcc: []model.Address{{Email: "dora@example.com"}}, PGP: both}
	saved := make(draft, pgp.PurposeDraft)
	if strings.Contains(saved, secretWord) || strings.Contains(saved, "Autocrypt") || !pgp.IsMIMEEncrypted([]byte(saved)) {
		t.Errorf("draft %q", saved)
	}
	if got := make(model.Draft{PGP: model.DraftPGP{Sign: true}}, pgp.PurposeDraft); got != string(raw) {
		t.Errorf("a signed draft: %q", got)
	}
	_, err = c.pgpOutgoing(&draft, from, raw, pgp.PurposeSend)
	pgpDetail(t, err, "pgp-locked")
	pgpDetail(t, c.pgpCheck(&draft, from), "pgp-locked")
	if err := c.unlockKeys(nil, pgpPassphrase); err != nil {
		t.Fatal(err)
	}
	if m := pgpOpen(t, c, []byte(saved)); pgpState(m) != "decrypted" {
		t.Errorf("the draft reads as %s", pgpState(m))
	}
	_, err = c.pgpOutgoing(&draft, from, raw, pgp.PurposeSend)
	wantError(t, err, apperr.Invalid, "There is no OpenPGP key for: carol@example.com, dora@example.com")
	wantError(t, c.pgpCheck(&draft, from), apperr.Invalid, "There is no OpenPGP key for: carol@example.com, dora@example.com")
	wantError(t, c.pgpCheck(&draft, model.Address{Email: bob}), apperr.Invalid, "There is no OpenPGP key for bob@lowmail.test.")
	if err := c.pgpCheck(&model.Draft{}, model.Address{Email: bob}); err != nil {
		t.Error(err)
	}
	// The user's own address needs no public key.
	draft.To, draft.Bcc = []model.Address{{Email: " Alice@LowMail.test "}}, nil
	if err := c.pgpCheck(&draft, from); err != nil {
		t.Error(err)
	}
	if m := pgpOpen(t, c, []byte(make(draft, pgp.PurposeSend))); pgpState(m) != "decrypted+verified" || model.Str(m.PGP.Signature.Source) != "own" {
		t.Errorf("sent %s", pgpState(m))
	}
}

func TestPGPRecommendsEncryption(t *testing.T) {
	c, _ := signIn(t)
	key := must(pgp.Generate("Bob", bob, pgpPassphrase))(t).Public()
	pgpImport(t, c, must(key.Armor())(t))
	// Bob prefers it.
	record := must(c.store.PGPPublic(alice, bob))(t)
	record.PreferEncrypt = true
	if err := c.store.SavePGPPublic(alice, record); err != nil {
		t.Fatal(err)
	}
	draft := &model.Draft{To: []model.Address{{Email: bob}}}
	settings := pgp.Settings{PreferEncrypt: true}
	recommends := func() bool {
		t.Helper()
		must(0, c.store.SetValue(alice, pgpKey, settings))(t)
		return c.pgpDefaults(draft, false).Encrypt
	}
	if recommends() || c.pgpDefaults(draft, true).Encrypt {
		t.Error("recommended without a key of one's own")
	}
	pgpGenerate(t, c)
	if !recommends() || c.pgpDefaults(draft, false).Sign {
		t.Error("everyone prefers encryption")
	}
	if ready := rpc[pgpReadiness](t, c, "pgp.recipients", `{"from":"alice@lowmail.test"}`); ready.Recommend || ready.Missing == nil {
		t.Errorf("recommended for nobody: %+v", ready)
	}
	draft.Cc = []model.Address{{Email: "carol@example.com"}}
	if recommends() || !c.pgpDefaults(draft, true).Encrypt {
		t.Error("Carol has no key; the answer to an encrypted message starts encrypted all the same")
	}
	draft.Cc = nil
	settings.PreferEncrypt = false
	if recommends() {
		t.Error("the user does not prefer it")
	}
	settings.PreferEncrypt = true
	record.PreferEncrypt = false
	must(0, c.store.SavePGPPublic(alice, record))(t)
	if recommends() {
		t.Error("Bob does not prefer it")
	}
	// Someone who writes from an address without a key.
	draft.From = &model.Address{Email: "other@lowmail.test"}
	if c.pgpDefaults(draft, true).Encrypt {
		t.Error("encrypted from an address without a key")
	}
}

func TestPGPAutocryptIsCollectedWithCare(t *testing.T) {
	c, _ := signIn(t)
	header := func(key *pgp.PublicKey, prefer bool) [2]string {
		field := pgp.AutocryptHeader(bob, prefer, must(key.Minimal(bob))(t))
		_, value, _ := strings.Cut(strings.ReplaceAll(field, "\r\n", ""), ":")
		return [2]string{"autocrypt", value}
	}
	first, second := must(pgp.Generate("Bob", bob, pgpPassphrase))(t).Public(), must(pgp.Generate("Bob", bob, pgpPassphrase))(t).Public()
	mail := func(at int64, key *pgp.PublicKey) *model.Message {
		m := &model.Message{Headers: [][2]string{{"Subject", "x"}, header(key, true)}}
		m.From, m.Date = []model.Address{{Email: bob}}, at
		return m
	}
	known := func() *store.PublicKeyRecord {
		t.Helper()
		return must(c.store.PGPPublic(alice, bob))(t)
	}
	spoofed := mail(1000, first)
	spoofed.Trust.Warnings = []model.TrustWarning{{}}
	failed := mail(1000, first)
	failed.Trust.Auth = &model.AuthSummary{Verdict: model.VerdictFail}
	other := mail(1000, first)
	other.From[0].Email = "carol@example.com"
	twice := mail(1000, first)
	twice.Headers = append(twice.Headers, header(second, false))
	nobody := mail(1000, first)
	nobody.From = nil
	for name, m := range map[string]*model.Message{"spoofed": spoofed, "failed": failed, "another sender": other, "two headers": twice, "no sender": nobody} {
		if c.collectAutocrypt(m); known() != nil {
			t.Fatalf("learned a key from a message that is %s", name)
		}
	}

	c.collectAutocrypt(mail(1000, first))
	if r := known(); r == nil || r.Fingerprint != first.Fingerprint() || r.SeenAt != 1000 || !r.PreferEncrypt || r.Source != "autocrypt" || !slices.Equal(r.KeyIDs, first.KeyIDs()) {
		t.Fatalf("collected %+v", r)
	}
	c.collectAutocrypt(mail(999, second))
	if known().Fingerprint != first.Fingerprint() {
		t.Error("an older message replaced the key")
	}
	// Not into the future: such a key could never be replaced.
	c.collectAutocrypt(mail(nowMS()+int64(time.Hour/time.Millisecond), second))
	if r := known(); r.Fingerprint != second.Fingerprint() || r.SeenAt > nowMS() {
		t.Errorf("newer key %+v", r)
	}
	// A key that the user chose stays, however much newer the message is.
	for _, source := range []string{"import", "attachment", "wkd"} {
		chosen := *known()
		chosen.Source, chosen.SeenAt = source, 1
		must(0, c.store.SavePGPPublic(alice, &chosen))(t)
		if c.collectAutocrypt(mail(nowMS(), first)); known().Source != source || known().Fingerprint != second.Fingerprint() {
			t.Errorf("a header replaced a key from %s: %+v", source, known())
		}
	}
	// The user's own addresses have their own keys.
	must(c.store.SaveIdentity(alice, model.Identity{Name: "Bob", Email: "Bob@LowMail.test"}))(t)
	must(c.store.DeletePGPPublic(alice, bob))(t)
	if c.collectAutocrypt(mail(5000, first)); known() != nil {
		t.Error("learned a key for one of the user's own addresses")
	}
}

func TestPGPKeysOverRPC(t *testing.T) {
	c, _ := signIn(t)
	wantError(t, rpcError(t, c, "pgp.generate", `{"email":"carol@example.com","passphrase":"correct horse"}`), apperr.Invalid, "Keys are made for the account's own addresses.")
	wantError(t, rpcError(t, c, "pgp.generate", `{"email":"alice@lowmail.test","passphrase":"short"}`), apperr.Invalid, "at least 8 characters")
	wantError(t, rpcError(t, c, "pgp.unlock", `{"passphrase":"x"}`), apperr.NotFound, "There is no OpenPGP key to unlock.")
	wantError(t, rpcError(t, c, "pgp.exportPublic", `{"fingerprint":""}`), apperr.NotFound, "The key no longer exists.")
	wantError(t, rpcError(t, c, "pgp.importPublic", `{"armored":"hello"}`), apperr.Invalid, "")
	wantError(t, rpcError(t, c, "pgp.importSecret", `{"armored":"hello","passphrase":"correct horse"}`), apperr.Invalid, "No OpenPGP secret key was found.")
	wantError(t, rpcError(t, c, "pgp.lookup", `{"email":"nobody"}`), apperr.Invalid, "Invalid e-mail address: nobody")
	wantError(t, rpcError(t, c, "pgp.nothing", `{}`), apperr.NotFound, "Unknown method: pgp.nothing")

	// What the interface reads.
	pgpGenerate(t, c)
	names := func(v map[string]any) string {
		var names []string
		for name := range v {
			names = append(names, name)
		}
		slices.Sort(names)
		return strings.Join(names, " ")
	}
	status := rpc[struct {
		Keys     []map[string]any `json:"keys"`
		Settings map[string]any   `json:"settings"`
	}](t, c, "pgp.status", `{}`)
	if got := names(status.Keys[0]); got != "algorithm canEncrypt created email emails expires fingerprint unlocked userId" {
		t.Errorf("a key has %s", got)
	}
	if got := names(status.Settings); got != "autoLockMinutes autocrypt preferEncrypt signAll" {
		t.Errorf("the settings have %s", got)
	}
	if got := names(rpc[map[string]any](t, c, "pgp.recipients", `{"from":"x"}`)); got != "fingerprint missing ownKey recommend signDefault unlocked" {
		t.Errorf("the readiness has %s", got)
	}
	pgpImport(t, c, pgpdemo.BobPublicKey)
	if got := names(rpc[[]map[string]any](t, c, "pgp.publicKeys", `{}`)[0]); got != "canEncrypt email fingerprint preferEncrypt seenAt source userId" {
		t.Errorf("a public key has %s", got)
	}
	rpc[any](t, c, "pgp.deletePublic", `{"email":"bob@lowmail.test"}`)
	if keys := rpc[[]publicKeyInfo](t, c, "pgp.publicKeys", ``); len(keys) > 0 {
		t.Errorf("still there: %+v", keys)
	}
}

func TestPGPUnlocksOnlyWhatIsAskedFor(t *testing.T) {
	c, _ := signIn(t)
	first := pgpGenerate(t, c)
	must(c.importSecret(pgpdemo.AliceSecretKey, pgpdemo.Passphrase))(t)
	unlocked := func() (open []string) {
		for _, k := range c.pgpStatus().Keys {
			if k.Unlocked {
				open = append(open, k.Fingerprint)
			}
		}
		return open
	}
	if len(unlocked()) != 2 {
		t.Fatalf("unlocked %q", unlocked())
	}
	c.keyring.LockAll()
	// One passphrase opens the keys it is for; the others do not matter.
	if err := c.unlockKeys(nil, pgpPassphrase); err != nil || !slices.Equal(unlocked(), []string{first}) {
		t.Errorf("%v, unlocked %q", err, unlocked())
	}
	c.keyring.LockAll()
	second := c.ownKeys()[1].Fingerprint
	pgpDetail(t, c.unlockKeys(&second, pgpPassphrase), "pgp-wrong-passphrase")
	if err := c.unlockKeys(model.Ptr(strings.ToLower(first)), pgpPassphrase); err != nil || !slices.Equal(unlocked(), []string{first}) {
		t.Errorf("%v, unlocked %q", err, unlocked())
	}
	// Closing locks everything, also what was being unlocked meanwhile.
	c.Close()
	if len(unlocked()) > 0 {
		t.Error("unlocked after Close")
	}
	if err := c.unlockKeys(nil, pgpPassphrase); err != nil || len(unlocked()) > 0 {
		t.Errorf("%v, unlocked %q after Close", err, unlocked())
	}
}

// What a domain publishes counts for the address that was asked about.
func TestPGPPublishedKeys(t *testing.T) {
	c, _ := signIn(t)
	binary := func(armored string) []byte {
		key := must(pgp.ReadPublicKey([]byte(armored)))(t)
		return must(key.Minimal(key.Emails()[0]))(t)
	}
	carol := must(must(pgp.Generate("Carol", "carol@example.com", pgpPassphrase))(t).Public().Armor())(t)
	const gone = "No key was published for "
	for name, data := range map[string][]byte{"nothing": nil, "another's key": binary(carol)} {
		_, err := c.keepPublished(bob, data)
		wantError(t, err, apperr.NotFound, gone+bob+".")
		if keys := must(c.store.PGPPublics(alice))(t); len(keys) > 0 {
			t.Errorf("%s: kept %+v", name, keys)
		}
	}
	kept := must(c.keepPublished(" Bob@LowMail.test ", slices.Concat(binary(carol), binary(pgpdemo.BobPublicKey))))(t)
	if len(kept) != 1 || kept[0].Email != bob || kept[0].Source != "wkd" || !kept[0].CanEncrypt || kept[0].SeenAt == 0 {
		t.Errorf("kept %+v", kept)
	}
	if keys := must(c.store.PGPPublics(alice))(t); len(keys) != 1 || keys[0].Email != bob {
		t.Errorf("stored %+v", keys)
	}
}
