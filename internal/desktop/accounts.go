package desktop

import (
	"cmp"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/LowBloat/LowMail/internal/address"
	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/cache"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/oauth"
	"github.com/LowBloat/LowMail/internal/secrets"
	"github.com/LowBloat/LowMail/internal/service"
)

// poolSize is how many IMAP connections an account may use.
const poolSize = 3

var errPasswordRequired = apperr.New(apperr.Auth, "password-required")

func (a *App) cacheFolder() string { return filepath.Join(a.folders.data, "cache") }

// cachePolicy: the app keeps a copy of the mail unless the user turns it off.
// An account whose stored password signed in before may open from it while the
// server cannot be reached.
func (a *App) cachePolicy(typedPassword bool) *cache.Policy {
	return &cache.Policy{Dir: a.cacheFolder(), DefaultOn: true, OfflineStart: !typedPassword}
}

func (a *App) account(id string) (model.AccountConfig, error) {
	accounts, err := a.store.Accounts()
	if err != nil {
		return model.AccountConfig{}, err
	}
	i := slices.IndexFunc(accounts, func(c model.AccountConfig) bool { return c.ID == id })
	if i < 0 {
		return model.AccountConfig{}, apperr.NewNotFound("Account not found.")
	}
	return accounts[i], nil
}

// client is the signed-in client of an account, signing in when needed. With
// a password, just typed, it always signs in again.
func (a *App) client(ctx context.Context, id, password string) (client, error) {
	if id == "" {
		return nil, apperr.NewInvalid("No account selected.")
	}
	current := func() client {
		if password != "" {
			return nil
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.clients[id]
	}
	if c := current(); c != nil {
		return c, nil
	}
	a.mu.Lock()
	gate := a.gates[id]
	if gate == nil {
		gate = make(chan struct{}, 1)
		a.gates[id] = gate
	}
	a.mu.Unlock()
	select {
	case gate <- struct{}{}:
		defer func() { <-gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// Another call may have signed in while this one waited.
	if c := current(); c != nil {
		return c, nil
	}
	for {
		a.mu.Lock()
		change := a.changes[id]
		a.mu.Unlock()
		c, err := a.newClient(ctx, id, password)
		if err != nil {
			return nil, err
		}
		a.mu.Lock()
		if a.changes[id] != change {
			// Its servers or its password are others by now.
			a.mu.Unlock()
			go c.Close()
			continue
		}
		if a.outboxClosed {
			c.SetOutboxOpen(false)
		}
		old := a.clients[id]
		a.clients[id] = c
		a.mu.Unlock()
		if old != nil {
			go old.Close()
		}
		if password != "" {
			if err := a.secrets.Set(secrets.PasswordID(id), password); err != nil {
				slog.Warn("the password could not be saved", "error", err)
			}
		}
		return c, nil
	}
}

func (a *App) newClient(ctx context.Context, id, password string) (client, error) {
	account, err := a.account(id)
	if err != nil {
		return nil, err
	}
	credentials := oauth.WithPassword(password)
	if password == "" {
		if credentials, err = a.savedCredentials(id, errPasswordRequired); err != nil {
			return nil, err
		}
	}
	options := service.Options{
		Account:     account,
		Credentials: credentials,
		Store:       a.store,
		Owner:       id,
		PoolSize:    poolSize,
		Cache:       a.cachePolicy(password != ""),
	}
	a.allow(&options)
	return a.signIn(ctx, options)
}

// savedCredentials are those an account signs in with without asking: the
// provider's token, else the password; the error missing when there is none.
func (a *App) savedCredentials(id string, missing error) (oauth.Credentials, error) {
	credentials, ok, err := a.storedGrant(id)
	if err != nil || ok {
		return credentials, err
	}
	password, ok := a.secrets.Get(secrets.PasswordID(id))
	if !ok {
		return oauth.Credentials{}, missing
	}
	return oauth.WithPassword(password), nil
}

// dropClient signs an account out: its settings changed, or it is gone.
func (a *App) dropClient(id string) {
	a.mu.Lock()
	c := a.clients[id]
	delete(a.clients, id)
	delete(a.watching, id)
	a.changes[id]++
	a.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

func (a *App) saveAccount(account model.AccountConfig, password, grant string) (model.AccountConfig, error) {
	account.Email = strings.TrimSpace(account.Email)
	if err := address.Validate(account.Email); err != nil {
		return account, err
	}
	if strings.TrimSpace(account.Username) == "" || grant != "" {
		// A provider's user name is the address.
		account.Username = account.Email
	}
	account.ID = cmp.Or(account.ID, uuid.NewString())
	// The credentials first: an address that does not match the provider's
	// sign-in leaves the account as it was.
	if grant != "" {
		if err := a.saveGrant(grant, account); err != nil {
			return account, err
		}
	} else if password != "" {
		if err := a.secrets.Set(secrets.PasswordID(account.ID), password); err != nil {
			return account, err
		}
		// A password replaces the provider sign-in.
		if err := a.forgetGrant(account.ID); err != nil {
			return account, err
		}
	}
	if err := a.store.SaveAccount(&account); err != nil {
		return account, err
	}
	// The identity name follows the account name the first time.
	if name := strings.TrimSpace(account.Name); name != "" {
		identities, err := a.store.Identities(account.ID)
		if err != nil {
			return account, err
		}
		if len(identities) == 0 {
			if _, err := a.store.IdentitiesOrDefault(account.ID, account.Email, name); err != nil {
				slog.Warn("the first identity could not be created", "error", err)
			}
		}
	}
	// Server settings may have changed: sign in again on next use.
	a.dropClient(account.ID)
	return account, nil
}

func (a *App) deleteAccount(id string) error {
	a.dropClient(id)
	a.secrets.Forget(secrets.PasswordID(id))
	if err := a.forgetGrant(id); err != nil {
		slog.Warn("how the account signed in could not be forgotten", "error", err)
	}
	a.secrets.Forget(secrets.AIKeyID(id))
	if err := a.store.DeleteAccount(id); err != nil {
		return err
	}
	// Again, for a sign-in that began meanwhile: it must not write the mail
	// back.
	a.dropClient(id)
	cache.RemoveFiles(a.cacheFolder(), id)
	return nil
}

// tryAccount signs in to the servers of an account that may not be saved yet.
func (a *App) tryAccount(ctx context.Context, account model.AccountConfig, password, grant string) error {
	var credentials oauth.Credentials
	var err error
	switch {
	case grant != "":
		credentials, err = a.signIns.peek(grant)
	case password != "":
		credentials = oauth.WithPassword(password)
	default:
		credentials, err = a.savedCredentials(account.ID, apperr.NewInvalid("Enter the password."))
	}
	if err != nil {
		return err
	}
	return a.testAccount(ctx, account, credentials)
}

func (a *App) connectAccount(ctx context.Context, id, password, grant string) (service.AccountInfo, error) {
	if grant != "" {
		// Signed in again with the provider: the new token replaces the old.
		account, err := a.account(id)
		if err != nil {
			return service.AccountInfo{}, err
		}
		if err := a.saveGrant(grant, account); err != nil {
			return service.AccountInfo{}, err
		}
		a.dropClient(id)
	}
	c, err := a.client(ctx, id, password)
	if err != nil {
		return service.AccountInfo{}, err
	}
	return c.Info(), nil
}

// hasCredentials: the account can sign in without asking, with a saved
// password or token.
func (a *App) hasCredentials(id string) bool {
	if _, ok := a.oauthSettings(id); ok {
		return a.secrets.Has(secrets.TokenID(id))
	}
	return a.secrets.Has(secrets.PasswordID(id))
}

type mailEvent struct {
	AccountID string          `json:"accountId"`
	Event     model.MailEvent `json:"event"`
}

// watch starts watching an account for new mail: its events reach the page as
// mail-event until it signs out.
func (a *App) watch(ctx context.Context, id string) error {
	c, err := a.client(ctx, id, "")
	if err != nil {
		return err
	}
	a.mu.Lock()
	watched := a.watching[id] == c
	if !watched {
		a.watching[id] = c
	}
	a.mu.Unlock()
	if watched {
		return nil
	}
	events, cancel := c.Subscribe()
	go func() {
		defer cancel()
		for event := range events {
			a.send("mail-event", mailEvent{AccountID: id, Event: event})
		}
	}()
	c.StartWatching()
	return nil
}
