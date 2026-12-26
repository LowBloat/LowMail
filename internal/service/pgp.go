package service

import (
	"context"
	"encoding/json/jsontext"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/compose"
	"github.com/LowBloat/LowMail/internal/message"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/netx"
	"github.com/LowBloat/LowMail/internal/pgp"
	"github.com/LowBloat/LowMail/internal/store"
)

// OpenPGP for the account (package pgp): protected messages read, outgoing
// ones protected, the account's keys and those of its correspondents.

const (
	// pgpKey has the user's OpenPGP settings in the store.
	pgpKey = "pgp"
	// maxPublicKeys are kept for an account.
	maxPublicKeys = 5000
	// maxAutoLock is the longest an unlocked key can stay without use, in
	// minutes.
	maxAutoLock = 24 * 60

	// Where a public key came from. Keys of one's own have sourceOwn.
	sourceOwn        = "own"
	sourceImport     = "import"
	sourceAttachment = "attachment"
	sourceWKD        = "wkd"
	sourceAutocrypt  = "autocrypt"

	// Details the interface knows: it asks for the passphrase, or says that it
	// was wrong.
	detailLocked   = "pgp-locked"
	detailMissing  = "pgp-missing-keys"
	detailWrongKey = "pgp-wrong-passphrase"
)

var (
	errKeyGone    = apperr.NewNotFound("The key no longer exists.")
	errKeyNoEmail = apperr.NewInvalid("The key has no e-mail address in its user ids.")
	errOpenLocked = apperr.NewInvalid("Unlock your OpenPGP key to open this message.").WithDetail(detailLocked)
)

func errKeyLocked(email string) error {
	return apperr.NewInvalid("Unlock the OpenPGP key of " + email + " first.").WithDetail(detailLocked)
}

func errNoOwnKey(email string) error {
	return apperr.NewInvalid("There is no OpenPGP key for " + email + ". Create or import one in Settings.")
}

func errMissingKeys(emails []string) error {
	return apperr.NewInvalid("There is no OpenPGP key for: " + strings.Join(emails, ", ")).WithDetail(detailMissing)
}

// ownKeyInfo is one of the account's keys, as the interface shows it.
type ownKeyInfo struct {
	pgp.KeyFacts
	// Email is the address it is bound to.
	Email    string `json:"email"`
	Unlocked bool   `json:"unlocked"`
}

// publicKeyInfo is a correspondent's key, as the interface shows it.
type publicKeyInfo struct {
	Email         string `json:"email"`
	Fingerprint   string `json:"fingerprint"`
	UserID        string `json:"userId"`
	Source        string `json:"source"`
	PreferEncrypt bool   `json:"preferEncrypt"`
	SeenAt        int64  `json:"seenAt"`
	CanEncrypt    bool   `json:"canEncrypt"`
}

func publicInfo(r *store.PublicKeyRecord) publicKeyInfo {
	key, err := pgp.ReadPublicKey([]byte(r.Armored))
	return publicKeyInfo{
		Email: r.Email, Fingerprint: r.Fingerprint, UserID: r.UserID, Source: r.Source,
		PreferEncrypt: r.PreferEncrypt, SeenAt: r.SeenAt, CanEncrypt: err == nil && key.CanEncrypt(),
	}
}

// pgpReadiness says whether a message can be signed and encrypted.
type pgpReadiness struct {
	// OwnKey: the sender has a key (to sign, and to read the copy in Sent).
	OwnKey bool `json:"ownKey"`
	// Unlocked: that key is, which signing needs.
	Unlocked    bool    `json:"unlocked"`
	Fingerprint *string `json:"fingerprint"`
	// Missing are the recipients without a usable public key.
	Missing []string `json:"missing"`
	// Recommend: encryption should start on (Autocrypt: everyone prefers it).
	Recommend bool `json:"recommend"`
	// SignDefault: new messages start signed.
	SignDefault bool `json:"signDefault"`
}

type pgpStatus struct {
	Keys     []ownKeyInfo `json:"keys"`
	Settings pgp.Settings `json:"settings"`
}

// dispatchPGP answers the pgp.* methods.
func (c *Client) dispatchPGP(ctx context.Context, method string, raw jsontext.Value) (any, error) {
	type (
		email struct {
			Email string `json:"email"`
		}
		fingerprint struct {
			Fingerprint string `json:"fingerprint"`
		}
		// Not there: every key.
		anyFingerprint struct {
			Fingerprint *string `json:"fingerprint"`
		}
		passphrase struct {
			Passphrase string `json:"passphrase"`
		}
		armored struct {
			Armored string `json:"armored"`
		}
		file struct {
			Filename string `json:"filename"`
			Armored  string `json:"armored"`
		}
	)
	switch method {
	case "pgp.status":
		return c.pgpStatus(), nil
	case "pgp.saveSettings":
		return answer(raw, func(p struct {
			Settings pgp.Settings `json:"settings"`
		}) (pgpStatus, error) {
			p.Settings.AutoLockMinutes = min(p.Settings.AutoLockMinutes, maxAutoLock)
			err := c.store.SetValue(c.owner, pgpKey, p.Settings)
			return c.pgpStatus(), err
		})

	// The account's own keys.
	case "pgp.generate":
		return answer(raw, func(p struct {
			email
			passphrase
			Name string `json:"name" default:""`
		}) (ownKeyInfo, error) {
			return c.generateKey(p.Email, p.Name, p.Passphrase)
		})
	case "pgp.importSecret":
		return answer(raw, func(p struct {
			armored
			passphrase
		}) (ownKeyInfo, error) {
			return c.importSecret(p.Armored, p.Passphrase)
		})
	case "pgp.unlock":
		return answer(raw, func(p struct {
			anyFingerprint
			passphrase
		}) (pgpStatus, error) {
			err := c.unlockKeys(p.Fingerprint, p.Passphrase)
			return c.pgpStatus(), err
		})
	case "pgp.lock":
		return answer(raw, func(p anyFingerprint) (pgpStatus, error) {
			if p.Fingerprint == nil {
				c.keyring.LockAll()
			} else {
				c.keyring.Lock(*p.Fingerprint)
			}
			return c.pgpStatus(), nil
		})
	case "pgp.deleteSecret":
		return answer(raw, func(p fingerprint) (pgpStatus, error) {
			c.keyring.Lock(p.Fingerprint)
			found, err := c.store.DeletePGPSecret(c.owner, p.Fingerprint)
			if err == nil && !found {
				err = errKeyGone
			}
			return c.pgpStatus(), err
		})
	case "pgp.exportPublic":
		return answer(raw, func(p fingerprint) (file, error) {
			for _, k := range c.ownKeys() {
				if sameFingerprint(k.Fingerprint, p.Fingerprint) {
					text, err := k.Public().Armor()
					return file{k.Email + "-" + lastOf(k.Fingerprint, 8) + ".asc", text}, err
				}
			}
			return file{}, errKeyGone
		})
	case "pgp.attachPublicKey":
		return answer(raw, func(p email) (model.Upload, error) {
			key := keyFor(c.ownKeys(), p.Email)
			if key == nil {
				return model.Upload{}, apperr.NewNotFound("There is no OpenPGP key for " + p.Email + ".")
			}
			text, err := key.Public().Armor()
			if err != nil {
				return model.Upload{}, err
			}
			return c.uploads.add("OpenPGP_0x"+lastOf(key.Fingerprint, 16)+".asc", "application/pgp-keys", []byte(text))
		})

	// The keys of the correspondents.
	case "pgp.publicKeys":
		records, err := c.store.PGPPublics(c.owner)
		keys := make([]publicKeyInfo, len(records))
		for i := range records {
			keys[i] = publicInfo(&records[i])
		}
		return result(keys, err)
	case "pgp.importPublic":
		return answer(raw, func(p armored) ([]publicKeyInfo, error) {
			return c.importPublic([]byte(p.Armored), sourceImport)
		})
	case "pgp.importAttachment":
		return answer(raw, func(p struct {
			messageParams
			Part string `json:"part"`
		}) ([]publicKeyInfo, error) {
			file, err := c.attachment(ctx, p.Folder, p.UID, p.Part)
			if err != nil {
				return nil, err
			}
			return c.importPublic(file.Data, sourceAttachment)
		})
	case "pgp.deletePublic":
		return perform(raw, func(p email) error {
			_, err := c.store.DeletePGPPublic(c.owner, p.Email)
			return err
		})
	case "pgp.lookup":
		return answer(raw, func(p email) ([]publicKeyInfo, error) { return c.lookUpKey(ctx, p.Email) })
	case "pgp.recipients":
		return answer(raw, func(p struct {
			From   string   `json:"from"`
			Emails []string `json:"emails" default:""`
		}) (pgpReadiness, error) {
			return c.pgpReadiness(p.From, p.Emails), nil
		})
	}
	return nil, unknownMethod(method)
}

func (c *Client) pgpStatus() pgpStatus {
	status := pgpStatus{Settings: c.pgpSettings()}
	for _, k := range c.ownKeys() {
		status.Keys = append(status.Keys, ownKeyInfo{k.Public().Facts(), k.Email, c.keyring.IsUnlocked(k.Fingerprint)})
	}
	return status
}

func (c *Client) pgpSettings() pgp.Settings {
	settings, ok, _ := c.store.Value[pgp.Settings](c.owner, pgpKey)
	if !ok {
		return pgp.DefaultSettings()
	}
	return settings
}

func lastOf(s string, n int) string { return s[max(len(s)-n, 0):] }

func sameFingerprint(a, b string) bool { return netx.LowerASCII(a) == netx.LowerASCII(b) }

// ---- keys ------------------------------------------------------------------

// ownKey is a key of the account as it is stored: locked.
type ownKey struct {
	store.SecretKeyRecord
	*pgp.SecretKey
}

func (k ownKey) String() string { return k.SecretKeyRecord.String() }

func (k ownKey) GoString() string { return k.String() }

// ownKeys are the account's keys; one that cannot be read is left out.
func (c *Client) ownKeys() []ownKey {
	records, err := c.store.PGPSecrets(c.owner)
	if err != nil {
		slog.Warn("OpenPGP keys not read", "err", err)
	}
	var keys []ownKey
	for _, r := range records {
		if key, err := pgp.ReadSecretKey(r.Armored); err == nil {
			keys = append(keys, ownKey{r, key})
		}
	}
	return keys
}

// keyFor is the key for one of the account's addresses: the one bound to it,
// else one whose user ids name it; nil when there is none.
func keyFor(own []ownKey, email string) *ownKey {
	email = netx.LowerASCII(strings.TrimSpace(email))
	i := slices.IndexFunc(own, func(k ownKey) bool { return k.Email == email })
	if i < 0 {
		i = slices.IndexFunc(own, func(k ownKey) bool { return k.Public().Names(email) })
	}
	if i < 0 {
		return nil
	}
	return &own[i]
}

// recipientKey is the key messages to email are encrypted with: the account's
// own for its addresses, else the correspondent's, with its record; nil when
// there is none that can encrypt.
func (c *Client) recipientKey(own []ownKey, email string) (*pgp.PublicKey, *store.PublicKeyRecord) {
	if mine := keyFor(own, email); mine != nil {
		return mine.Public(), nil
	}
	record, err := c.store.PGPPublic(c.owner, email)
	if err != nil || record == nil {
		return nil, nil
	}
	key, err := pgp.ReadPublicKey([]byte(record.Armored))
	if err != nil || !key.CanEncrypt() {
		return nil, nil
	}
	return key, record
}

func (c *Client) generateKey(email, name, passphrase string) (ownKeyInfo, error) {
	if !c.myAddresses()[netx.LowerASCII(strings.TrimSpace(email))] {
		return ownKeyInfo{}, apperr.NewInvalid("Keys are made for the account's own addresses.")
	}
	key, err := pgp.Generate(name, email, passphrase)
	if err != nil {
		return ownKeyInfo{}, err
	}
	return c.keepSecret(key, passphrase)
}

func (c *Client) importSecret(armored, passphrase string) (ownKeyInfo, error) {
	key, err := pgp.ReadSecretKey(armored)
	if err != nil {
		return ownKeyInfo{}, err
	}
	if !key.FullyLocked() {
		// A key exported without protection gets it before it is stored.
		if err := pgp.CheckPassphrase(passphrase); err != nil {
			return ownKeyInfo{}, err
		}
		if key, err = key.Unlock(""); err != nil {
			return ownKeyInfo{}, err
		}
		if key, err = key.Lock(passphrase); err != nil {
			return ownKeyInfo{}, err
		}
	}
	return c.keepSecret(key, passphrase)
}

// keepSecret stores a locked key, if passphrase opens it, and leaves it
// unlocked in the keyring.
func (c *Client) keepSecret(key *pgp.SecretKey, passphrase string) (ownKeyInfo, error) {
	public := key.Public()
	emails, mine := public.Emails(), c.myAddresses()
	if len(emails) == 0 {
		return ownKeyInfo{}, errKeyNoEmail
	}
	email := emails[max(slices.IndexFunc(emails, func(e string) bool { return mine[e] }), 0)]
	// Armor refuses a key without protection.
	armored, err := key.Armor()
	if err != nil {
		return ownKeyInfo{}, err
	}
	unlocked, err := key.Unlock(passphrase)
	if err != nil {
		return ownKeyInfo{}, err
	}
	record := store.SecretKeyRecord{
		Fingerprint: public.Fingerprint(), Email: email, UserID: public.UserID(), AddedAt: nowMS(), Armored: armored,
	}
	if err := c.store.SavePGPSecret(c.owner, &record); err != nil {
		return ownKeyInfo{}, err
	}
	c.keepUnlocked(record.Fingerprint, unlocked)
	return ownKeyInfo{public.Facts(), email, true}, nil
}

// keepUnlocked puts a key in the keyring, for as long as the user set.
// Unlocking takes a while: when the client closed meanwhile, which locks every
// key, it stays out.
func (c *Client) keepUnlocked(fingerprint string, key *pgp.SecretKey) {
	idle := time.Duration(c.pgpSettings().AutoLockMinutes) * time.Minute
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closing {
		c.keyring.Insert(fingerprint, key, idle)
	}
}

// unlockKeys unlocks the keys that passphrase opens, or only the one with a
// fingerprint. It fails when it opens none.
func (c *Client) unlockKeys(fingerprint *string, passphrase string) error {
	var failed error = apperr.NewNotFound("There is no OpenPGP key to unlock.")
	opened := false
	for _, k := range c.ownKeys() {
		if fingerprint != nil && !sameFingerprint(k.Fingerprint, *fingerprint) {
			continue
		}
		unlocked, err := k.Unlock(passphrase)
		switch {
		case err == nil:
			c.keepUnlocked(k.Fingerprint, unlocked)
			opened = true
		case apperr.Is(err, apperr.Auth):
			// Not an Auth error, which would be about the mail account.
			failed = apperr.NewInvalid("Wrong passphrase.").WithDetail(detailWrongKey)
		default:
			failed = err
		}
	}
	if opened {
		return nil
	}
	return failed
}

func (c *Client) importPublic(data []byte, source string) ([]publicKeyInfo, error) {
	keys, err := pgp.ReadPublicKeys(data)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, apperr.NewInvalid("No OpenPGP public key was found.")
	}
	var kept []publicKeyInfo
	for _, key := range keys {
		infos, err := c.keepPublic(key, source, key.Emails())
		if err != nil {
			return nil, err
		}
		kept = append(kept, infos...)
	}
	return kept, nil
}

// keepPublic stores a key for addresses in its user ids.
func (c *Client) keepPublic(key *pgp.PublicKey, source string, emails []string) ([]publicKeyInfo, error) {
	if len(emails) == 0 {
		return nil, errKeyNoEmail
	}
	known, err := c.store.PGPPublics(c.owner)
	if err != nil {
		return nil, err
	}
	if len(known)+len(emails) > maxPublicKeys {
		return nil, apperr.New(apperr.TooLarge, "Too many public keys. Remove some first.")
	}
	armored, err := key.Armor()
	if err != nil {
		return nil, err
	}
	var kept []publicKeyInfo
	for _, email := range emails {
		record := publicRecord(key, email, source, armored)
		record.SeenAt = nowMS()
		if err := c.store.SavePGPPublic(c.owner, record); err != nil {
			return nil, err
		}
		kept = append(kept, publicInfo(record))
	}
	return kept, nil
}

func publicRecord(key *pgp.PublicKey, email, source, armored string) *store.PublicKeyRecord {
	return &store.PublicKeyRecord{
		Email: email, Fingerprint: key.Fingerprint(), KeyIDs: key.KeyIDs(), UserID: key.UserID(), Source: source, Armored: armored,
	}
}

// lookUpKey asks the domain of an address for its key (Web Key Directory) and
// keeps it.
func (c *Client) lookUpKey(ctx context.Context, email string) ([]publicKeyInfo, error) {
	if err := address.Validate(email); err != nil {
		return nil, err
	}
	data, _, err := pgp.FetchWKD(ctx, email, netx.Strict)
	if err != nil {
		return nil, err
	}
	return c.keepPublished(email, data)
}

// keepPublished keeps the key of email from what its domain published, and
// for that address only: a domain has no say about others.
func (c *Client) keepPublished(email string, data []byte) ([]publicKeyInfo, error) {
	var keys []*pgp.PublicKey
	if len(data) > 0 {
		var err error
		if keys, err = pgp.ReadPublicKeys(data); err != nil {
			return nil, err
		}
	}
	for _, key := range keys {
		if key.Names(email) {
			return c.keepPublic(key, sourceWKD, []string{netx.LowerASCII(strings.TrimSpace(email))})
		}
	}
	return nil, apperr.NewNotFound("No key was published for " + email + ".")
}

// collectAutocrypt learns the key of a sender from an Autocrypt header (Level
// 1, kept simple): only from messages whose sender is not in doubt, never
// over a key the user imported or looked up, and only from a message newer
// than the one the stored key came with.
func (c *Client) collectAutocrypt(m *model.Message) {
	if len(m.From) == 0 || len(m.Trust.Warnings) > 0 || m.Trust.Auth != nil && m.Trust.Auth.Verdict == model.VerdictFail {
		return
	}
	from := m.From[0].Email
	var values []string
	for _, h := range m.Headers {
		if netx.LowerASCII(h[0]) == "autocrypt" {
			values = append(values, h[1])
		}
	}
	header, ok := pgp.PickAutocrypt(values, from)
	if !ok || c.myAddresses()[netx.LowerASCII(from)] {
		return
	}
	key, err := pgp.ReadPublicKey(header.KeyData)
	if err != nil || !key.CanEncrypt() {
		return
	}
	date := min(m.Date, nowMS())
	known, err := c.store.PGPPublic(c.owner, header.Addr)
	if err != nil {
		return
	}
	if known != nil {
		same := known.Fingerprint == key.Fingerprint() && known.PreferEncrypt == header.PreferEncrypt
		if known.Source != sourceAutocrypt || known.SeenAt > date || same && known.SeenAt == date {
			return
		}
	} else if all, err := c.store.PGPPublics(c.owner); err != nil || len(all) >= maxPublicKeys {
		return
	}
	armored, err := key.Armor()
	if err != nil {
		return
	}
	record := publicRecord(key, header.Addr, sourceAutocrypt, armored)
	record.PreferEncrypt, record.SeenAt = header.PreferEncrypt, date
	if err := c.store.SavePGPPublic(c.owner, record); err != nil {
		slog.Warn("Autocrypt key not kept", "err", err)
	}
}

// ---- reading ---------------------------------------------------------------

// openPGP opens a message with what the account knows: its unlocked keys (with
// secret), and the public keys it collected.
func (c *Client) openPGP(raw []byte, secret bool, from []model.Address) pgp.Opened {
	own := c.ownKeys()
	var known pgp.Context
	for _, k := range own {
		mine := pgp.OwnKey{Fingerprint: k.Fingerprint, KeyIDs: k.Public().KeyIDs()}
		if secret {
			mine.Unlocked, _ = c.keyring.Get(k.Fingerprint)
		}
		known.Own = append(known.Own, mine)
	}
	known.Lookup = func(ids []string) []pgp.KnownKey {
		named := func(id string) bool { return slices.Contains(ids, id) }
		var found []pgp.KnownKey
		have := map[string]bool{}
		for i, k := range own {
			if slices.ContainsFunc(known.Own[i].KeyIDs, named) {
				have[k.Fingerprint] = true
				found = append(found, pgp.KnownKey{Key: k.Public(), Source: sourceOwn})
			}
		}
		records, _ := c.store.PGPPublics(c.owner)
		for _, r := range records {
			// One key may be there for several addresses.
			if have[r.Fingerprint] || !slices.ContainsFunc(r.KeyIDs, named) {
				continue
			}
			if key, err := pgp.ReadPublicKey([]byte(r.Armored)); err == nil {
				have[r.Fingerprint] = true
				found = append(found, pgp.KnownKey{Key: key, Source: r.Source})
			}
		}
		return found
	}
	sender := ""
	if len(from) > 0 {
		sender = from[0].Email
	}
	return pgp.Open(raw, &known, sender)
}

// readProtected opens the message m that was parsed from raw, when it is
// encrypted or signed: it returns the decrypted message, or m with PGP saying
// why not and without its text. Errors are for what cannot be read at all. It
// also learns the sender's key from an Autocrypt header.
func (c *Client) readProtected(raw []byte, m *model.Message, opts message.ReadOptions) (*model.Message, error) {
	c.collectAutocrypt(m)
	if !pgp.HasPGP(raw) {
		return m, nil
	}
	opened := c.openPGP(raw, pgp.IsEncrypted(raw), m.From)
	if opened.Raw != nil {
		shown, err := message.Parse(opened.Raw, m.Folder, m.UID, m.Flags, opts)
		if err != nil {
			return nil, err
		}
		shown.Size = m.Size
		m = shown
	}
	showPGP(m, opened, opts.AllowRemote)
	return m, nil
}

// readableRaw is the source of a message to take parts from: the decrypted
// content of an encrypted one (its key must be unlocked), else c.raw.
func (c *Client) readableRaw(ctx context.Context, folder string, uid uint32) ([]byte, error) {
	raw, err := c.raw(ctx, folder, uid)
	if err != nil || !pgp.IsMIMEEncrypted(raw) {
		return raw, err
	}
	opened := c.openPGP(raw, true, nil)
	if opened.Raw != nil {
		return opened.Raw, nil
	}
	var outcome model.Decryption
	if opened.Info != nil && opened.Info.Decryption != nil {
		outcome = *opened.Info.Decryption
	}
	switch outcome {
	case model.DecryptionLocked:
		return nil, errOpenLocked
	case model.DecryptionNoKey:
		return nil, apperr.NewInvalid("This message is encrypted for a key you do not have.")
	}
	return nil, apperr.NewInvalid("This encrypted message could not be decrypted.")
}

// openInline is readProtected for the PGP blocks in the text of a message
// that is about to be answered: it puts the decrypted text in m.
func (c *Client) openInline(raw []byte, m *model.Message) {
	if !pgp.IsMIMEEncrypted(raw) && pgp.HasPGP(raw) {
		showPGP(m, c.openPGP(raw, true, m.From), false)
	}
}

// hideEncrypted sets PGP of an encrypted message that is read without
// decrypting it, and leaves out its text.
func hideEncrypted(raw []byte, m *model.Message) {
	if pgp.IsEncrypted(raw) {
		showPGP(m, pgp.Opened{Info: &model.PGPInfo{Encrypted: true, Inline: !pgp.IsMIMEEncrypted(raw)}}, false)
	}
}

// showPGP puts what OpenPGP says on a message: the decrypted text of an inline
// block, no body for what could not be decrypted, and the signature not as an
// attachment.
func showPGP(m *model.Message, opened pgp.Opened, allowRemote bool) {
	info := opened.Info
	if info == nil {
		return
	}
	switch {
	case opened.InlineText != nil:
		m.Text, m.HTML = message.ShowText(*opened.InlineText, allowRemote)
	case info.Encrypted && (info.Decryption == nil || *info.Decryption != model.Decrypted):
		m.Text, m.HTML = nil, nil
		if !info.Inline {
			m.Attachments = nil
		}
	}
	m.Attachments = slices.DeleteFunc(m.Attachments, func(a model.AttachmentInfo) bool {
		return a.ContentType == "application/pgp-signature" || a.ContentType == "application/pgp-encrypted"
	})
	m.HasAttachments = slices.ContainsFunc(m.Attachments, func(a model.AttachmentInfo) bool { return !a.Inline })
	m.PGP = info
}

// ---- writing ---------------------------------------------------------------

// pgpOutgoing signs and encrypts a message that was built, as draft asks. One
// that is sent also gets the Autocrypt header, when the sender has a key.
func (c *Client) pgpOutgoing(draft *model.Draft, from model.Address, raw []byte, purpose pgp.Purpose) ([]byte, error) {
	sign, encrypt := draft.PGP.Sign && purpose != pgp.PurposeDraft, draft.PGP.Encrypt
	if purpose == pgp.PurposeDraft && !encrypt {
		return raw, nil
	}
	own, settings := c.ownKeys(), c.pgpSettings()
	mine := keyFor(own, from.Email)
	var protection pgp.Protection
	if mine != nil && purpose != pgp.PurposeDraft && settings.Autocrypt {
		data, err := mine.Public().Minimal(from.Email)
		if err != nil {
			return nil, err
		}
		protection.Autocrypt = pgp.AutocryptHeader(from.Email, settings.PreferEncrypt, data)
	}
	if (sign || encrypt) && mine == nil {
		return nil, errNoOwnKey(from.Email)
	}
	if sign {
		unlocked, ok := c.keyring.Get(mine.Fingerprint)
		if !ok {
			return nil, errKeyLocked(from.Email)
		}
		protection.Sign = unlocked
	}
	if encrypt {
		// The sender reads the copy in Sent, and drafts are for them alone.
		protection.EncryptTo = []*pgp.PublicKey{mine.Public()}
	}
	if encrypt && purpose != pgp.PurposeDraft {
		var missing []string
		add := func(to *[]*pgp.PublicKey, list []model.Address) {
			for _, a := range list {
				if key, _ := c.recipientKey(own, a.Email); key != nil {
					*to = append(*to, key)
				} else {
					missing = append(missing, a.Email)
				}
			}
		}
		add(&protection.EncryptTo, draft.To)
		add(&protection.EncryptTo, draft.Cc)
		add(&protection.Hidden, draft.Bcc)
		if len(missing) > 0 {
			return nil, errMissingKeys(missing)
		}
	}
	return pgp.Protect(raw, protection)
}

// pgpCheck reports what would keep draft from being signed or encrypted as it
// asks, before it is held for later.
func (c *Client) pgpCheck(draft *model.Draft, from model.Address) error {
	if draft.PGP.IsOff() {
		return nil
	}
	ready := c.pgpReadiness(from.Email, compose.EnvelopeRecipients(draft))
	switch {
	case !ready.OwnKey:
		return errNoOwnKey(from.Email)
	case draft.PGP.Sign && !ready.Unlocked:
		return errKeyLocked(from.Email)
	case draft.PGP.Encrypt && len(ready.Missing) > 0:
		return errMissingKeys(ready.Missing)
	}
	return nil
}

// pgpReadiness is what the editor shows for a sender and recipients.
func (c *Client) pgpReadiness(from string, recipients []string) pgpReadiness {
	settings, own := c.pgpSettings(), c.ownKeys()
	var ready pgpReadiness
	allPrefer := true
	for _, email := range recipients {
		key, record := c.recipientKey(own, email)
		if key == nil {
			ready.Missing = append(ready.Missing, email)
		}
		allPrefer = allPrefer && key != nil && (record == nil || record.PreferEncrypt)
	}
	if mine := keyFor(own, from); mine != nil {
		ready.OwnKey = true
		ready.Unlocked = c.keyring.IsUnlocked(mine.Fingerprint)
		ready.Fingerprint = &mine.Fingerprint
		ready.Recommend = settings.PreferEncrypt && len(recipients) > 0 && allPrefer
		ready.SignDefault = settings.SignAll
	}
	return ready
}

// pgpDefaults is what the editor starts with for draft; the answer to an
// encrypted message is encrypted.
func (c *Client) pgpDefaults(draft *model.Draft, originalEncrypted bool) model.DraftPGP {
	from := c.Account().Email
	if draft.From != nil {
		from = draft.From.Email
	}
	ready := c.pgpReadiness(from, compose.EnvelopeRecipients(draft))
	return model.DraftPGP{Sign: ready.SignDefault, Encrypt: ready.OwnKey && (originalEncrypted || ready.Recommend)}
}
