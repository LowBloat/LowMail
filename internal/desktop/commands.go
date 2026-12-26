package desktop

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/menubar"
	"github.com/LowBloat/LowMail/internal/model"
	"github.com/LowBloat/LowMail/internal/service"
	"github.com/LowBloat/LowMail/internal/updater"
)

// Service is what the interface sees of the app: one method, called with the
// name of a command and its named arguments (src/lib/host.ts).
type Service struct {
	commands map[string]handler
}

// NewService binds the commands to an app.
func NewService(a *App) *Service { return &Service{commands: a.commands()} }

// Invoke runs a command. Results and errors are encoded here, by the rules of
// the engine's types: Wails would use those of encoding/json before v2, and
// Android's bridge only passes the text of an error.
func (s *Service) Invoke(ctx context.Context, command string, args jsontext.Value) (jsontext.Value, error) {
	result, err := s.run(ctx, command, args)
	if err == nil {
		var encoded jsontext.Value
		if encoded, err = encode(result); err == nil {
			return encoded, nil
		}
	}
	return nil, commandError{apperr.From(err)}
}

func (s *Service) run(ctx context.Context, command string, args jsontext.Value) (result any, err error) {
	run, ok := s.commands[command]
	if !ok {
		return nil, apperr.NewInvalid("This build of LowMail cannot do that yet (" + command + ").")
	}
	defer func() {
		// One broken message must not end the app, which may hold others.
		if r := recover(); r != nil {
			slog.Error("panic in a command", "command", command, "panic", r, "stack", string(debug.Stack()))
			err = apperr.NewInternal("Something went wrong.").WithDetail(fmt.Sprintf("%s: %v", command, r))
		}
	}()
	return run(ctx, args)
}

// encode writes JSON for the page. A text that is not UTF-8 all the way keeps
// the rest of it.
func encode(v any) (jsontext.Value, error) {
	return json.Marshal(v, jsontext.AllowInvalidUTF8(true))
}

// commandError is an error whose text is the JSON of the engine's error.
type commandError struct{ err *apperr.Error }

func (e commandError) Error() string {
	text, err := encode(e.err)
	if err != nil {
		return e.err.Message
	}
	return string(text)
}

func (e commandError) Unwrap() error { return e.err }

// MarshalError gives the interface the engine's error as the cause of the
// error Wails throws in the page.
func MarshalError(err error) []byte {
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok {
		return nil
	}
	text, err := encode(e)
	if err != nil {
		return nil
	}
	return text
}

type handler func(ctx context.Context, args jsontext.Value) (any, error)

// command makes a handler of a function that takes the arguments as A.
// Without the required ones it is not called.
func command[A, R any](run func(ctx context.Context, args A) (R, error), required ...string) handler {
	return func(ctx context.Context, raw jsontext.Value) (any, error) {
		var args A
		if len(raw) == 0 || raw.Kind() == 'n' {
			raw = jsontext.Value("{}")
		}
		err := requireKeys(raw, required...)
		if err == nil {
			err = json.Unmarshal(raw, &args)
		}
		if err != nil {
			return nil, apperr.NewInvalid("Invalid arguments.").WithDetail(errorDetail(err))
		}
		return run(ctx, args)
	}
}

// action is command for a function without a result.
func action[A any](run func(ctx context.Context, args A) error, required ...string) handler {
	return command(func(ctx context.Context, args A) (any, error) { return nil, run(ctx, args) }, required...)
}

func errorDetail(err error) string {
	if e, ok := errors.AsType[*apperr.Error](err); ok && e.Detail != "" {
		return e.Detail
	}
	return err.Error()
}

// requireKeys wants an object that has each key with a value other than null.
func requireKeys(object jsontext.Value, keys ...string) error {
	found := map[string]bool{}
	d := jsontext.NewDecoder(bytes.NewBuffer(object))
	if start, err := d.ReadToken(); err != nil {
		return err
	} else if start.Kind() != '{' {
		return errors.New("an object is expected")
	}
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return err
		}
		key := name.String()
		found[key] = d.PeekKind() != 'n'
		if err := d.SkipValue(); err != nil {
			return err
		}
	}
	for _, key := range keys {
		if !found[key] {
			return fmt.Errorf("%q is missing", key)
		}
	}
	return nil
}

type none struct{}

type accountID struct {
	ID string `json:"id"`
}

type onOff struct {
	On bool `json:"on"`
}

type emailArgs struct {
	Email string `json:"email"`
}

type ofAccount struct {
	AccountID string `json:"accountId"`
}

type ofMessage struct {
	AccountID string `json:"accountId"`
	Folder    string `json:"folder"`
	UID       uint32 `json:"uid"`
	Part      string `json:"part"`
}

type accountArgs struct {
	Account model.AccountConfig `json:"account"`
	// Password just typed, or the name of a finished sign-in with a provider.
	Password   string `json:"password"`
	OAuthGrant string `json:"oauthGrant"`
}

// commands is everything the interface can ask, by name.
func (a *App) commands() map[string]handler {
	commands := map[string]handler{
		"app_version": command(func(context.Context, none) (string, error) { return a.version, nil }),
		"rpc": command(func(ctx context.Context, args struct {
			AccountID string         `json:"accountId"`
			Method    string         `json:"method"`
			Params    jsontext.Value `json:"params"`
		}) (any, error) {
			c, err := a.client(ctx, args.AccountID, "")
			if err != nil {
				return nil, err
			}
			if args.Params == nil {
				args.Params = jsontext.Value("{}")
			}
			return c.Dispatch(ctx, args.Method, args.Params)
		}, "method"),

		"accounts_list": command(func(context.Context, none) ([]model.AccountConfig, error) { return a.store.Accounts() }),
		"account_save": command(func(_ context.Context, args accountArgs) (model.AccountConfig, error) {
			return a.saveAccount(args.Account, args.Password, args.OAuthGrant)
		}, "account"),
		"account_delete": action(func(_ context.Context, args accountID) error { return a.deleteAccount(args.ID) }, "id"),
		"account_test": action(func(ctx context.Context, args accountArgs) error {
			return a.tryAccount(ctx, args.Account, args.Password, args.OAuthGrant)
		}, "account"),
		"account_discover": command(func(ctx context.Context, args emailArgs) (model.AccountConfig, error) {
			return a.discoverAccount(ctx, args.Email)
		}, "email"),
		"account_connect": command(func(ctx context.Context, args struct {
			ID         string `json:"id"`
			Password   string `json:"password"`
			OAuthGrant string `json:"oauthGrant"`
		}) (service.AccountInfo, error) {
			return a.connectAccount(ctx, args.ID, args.Password, args.OAuthGrant)
		}, "id"),
		"account_has_password": command(func(_ context.Context, args accountID) (bool, error) {
			return a.hasCredentials(args.ID), nil
		}, "id"),
		"watch": action(func(ctx context.Context, args ofAccount) error { return a.watch(ctx, args.AccountID) }, "accountId"),

		"oauth_providers": command(func(ctx context.Context, args emailArgs) (providerList, error) {
			return a.oauthProviders(ctx, args.Email), nil
		}),
		"oauth_sign_in": command(func(ctx context.Context, args struct {
			Request signInRequest `json:"request"`
		}) (*signInResult, error) {
			return a.oauthSignIn(ctx, args.Request)
		}, "request"),
		"oauth_cancel": action(func(context.Context, none) error { a.signIns.stop(); return nil }),
		"account_oauth": command(func(_ context.Context, args accountID) (*accountAuth, error) {
			return a.accountOAuth(args.ID), nil
		}, "id"),

		"upload": command(func(ctx context.Context, args struct {
			AccountID   string `json:"accountId"`
			Filename    string `json:"filename"`
			ContentType string `json:"contentType"`
			Data        []byte `json:"data"`
			// A large file comes in pieces of the same Transfer, all but the
			// last with More.
			Transfer string `json:"transfer"`
			More     bool   `json:"more"`
		}) (*model.Upload, error) {
			data, whole, err := a.pieces.add(args.Transfer, args.Data, args.More)
			if err != nil || !whole {
				return nil, err
			}
			return a.upload(ctx, args.AccountID, args.Filename, args.ContentType, data)
		}, "filename", "data"),
		"upload_pick": command(func(ctx context.Context, args ofAccount) ([]model.Upload, error) {
			return a.pickUploads(ctx, args.AccountID)
		}),
		"attachment_save": command(func(ctx context.Context, args ofMessage) (bool, error) {
			return a.saveAttachment(ctx, args)
		}, "folder", "uid", "part"),
		"attachment_open": action(func(ctx context.Context, args ofMessage) error {
			return a.openAttachment(ctx, args)
		}, "folder", "uid", "part"),
		"message_save": command(func(ctx context.Context, args ofMessage) (bool, error) {
			return a.saveMessage(ctx, args)
		}, "folder", "uid"),
		"text_save": command(func(_ context.Context, args struct {
			Filename string `json:"filename"`
			Text     string `json:"text"`
		}) (bool, error) {
			return a.host.saveFile(safeName(args.Filename), []byte(args.Text))
		}, "filename", "text"),

		"open_external": action(func(_ context.Context, args struct {
			URL string `json:"url"`
		}) error {
			return a.openURL(args.URL)
		}, "url"),
		"startup_urls": command(func(context.Context, none) ([]string, error) { return a.startupLinks(), nil }),
		"window_painted": action(func(_ context.Context, args struct {
			Background string `json:"background"`
		}) error {
			return a.windowPainted(args.Background)
		}, "background"),
		"legacy_storage": command(func(context.Context, none) (map[string]string, error) { return a.legacyStorage(), nil }),

		"notify": action(func(_ context.Context, args struct {
			Title string `json:"title"`
			Body  string `json:"body"`
			Tag   string `json:"tag"`
		}) error {
			return a.host.notify(args.Title, args.Body, args.Tag)
		}, "title"),
		"notifications_allowed": command(func(context.Context, none) (bool, error) { return a.host.notificationsAllowed() }),

		"outbox_close": action(func(ctx context.Context, _ none) error { a.closeOutboxes(ctx); return nil }),
		"outbox_open":  action(func(context.Context, none) error { a.openOutboxes(); return nil }),

		"update_policy": command(func(context.Context, none) (updater.Policy, error) { return a.updates.Policy(), nil }),
		"update_check": command(func(ctx context.Context, _ none) (*updater.Release, error) {
			if a.mobile {
				// The APK, or a store, brings the updates.
				return nil, nil
			}
			return a.updates.Check(ctx)
		}),
		"update_download": command(func(ctx context.Context, args struct {
			Version string `json:"version"`
		}) (*updater.Release, error) {
			return a.updates.Download(ctx, args.Version)
		}, "version"),
		"update_install": action(func(ctx context.Context, _ none) error { return a.updates.Install(ctx) }),
		"update_cancel":  action(func(context.Context, none) error { a.updates.Cancel(); return nil }),

		"desktop_settings":  command(func(context.Context, none) (desktopSettings, error) { return a.desktopSettings(), nil }),
		"set_close_to_tray": action(func(_ context.Context, args onOff) error { return a.setCloseToTray(args.On) }, "on"),
		"set_autostart":     action(func(_ context.Context, args onOff) error { return a.startWithSystem(args.On) }, "on"),
		"set_tray_language": action(func(_ context.Context, args struct {
			Language string `json:"language"`
		}) error {
			a.host.setTrayLabels(trayLabels(args.Language))
			return nil
		}, "language"),
		"set_tray_unread": action(func(_ context.Context, args struct {
			Count uint32 `json:"count"`
			Text  string `json:"text"`
		}) error {
			a.host.setTrayTooltip(trayTooltip(args.Count, args.Text))
			return nil
		}, "count", "text"),
		"set_app_menu": action(func(_ context.Context, bar menubar.Description) error { a.host.setMenuBar(bar); return nil }),
	}
	if a.mobile {
		for _, name := range []string{
			"update_download", "update_install",
			"desktop_settings", "set_close_to_tray", "set_autostart", "set_tray_language", "set_tray_unread", "set_app_menu",
		} {
			commands[name] = func(context.Context, jsontext.Value) (any, error) {
				return nil, apperr.NewUnsupported("Not available on this device.")
			}
		}
	}
	return commands
}
