// Package secretservice keeps secrets in the Secret Service of Linux desktops
// (GNOME Keyring, KWallet, KeePassXC), which speaks over the session's D-Bus.
//
// Items are found by their attributes. The versions of LowMail up to 0.3.0
// (Rust's keyring 3.6) wrote service, username, target=default and
// application=rust-keyring, and looked in every collection; this client finds
// those, changes them in place and creates its own with the same attributes.
// (github.com/zalando/go-keyring would create a second item next to them, and
// then find either.)
//
// https://specifications.freedesktop.org/secret-service/
package secretservice

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"
)

// ErrNotFound reports that no item matches.
var ErrNotFound = errors.New("not in the keyring")

var errDismissed = errors.New("the keyring was not unlocked")

const (
	busName     = "org.freedesktop.secrets"
	servicePath = dbus.ObjectPath("/org/freedesktop/secrets")
	// noObject is how the service says "none" where it returns a path.
	noObject = dbus.ObjectPath("/")

	serviceInterface    = "org.freedesktop.Secret.Service"
	collectionInterface = "org.freedesktop.Secret.Collection"
	itemInterface       = "org.freedesktop.Secret.Item"
	promptInterface     = "org.freedesktop.Secret.Prompt"
)

// How long a call may take, and how long the user has to answer a prompt.
const (
	callTimeout   = 30 * time.Second
	promptTimeout = 10 * time.Minute
)

// Client is the items of one service; user names tell them apart.
type Client struct {
	service string
	connect func(context.Context) (*dbus.Conn, error)
}

// New returns the items of service.
func New(service string) *Client {
	return &Client{service: service, connect: func(ctx context.Context) (*dbus.Conn, error) {
		// A connection of its own: closing it closes the session too.
		return dbus.ConnectSessionBus(dbus.WithContext(ctx))
	}}
}

// secret is the structure (oayays) of the specification.
type secret struct {
	Session     dbus.ObjectPath
	Parameters  []byte
	Value       []byte
	ContentType string
}

// session is one connection to the service.
type session struct {
	*dbus.Conn
	ctx     context.Context
	service string
	path    dbus.ObjectPath
}

// with connects, runs f and disconnects.
func (c *Client) with(f func(*session) error) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, err := c.connect(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return f(&session{Conn: conn, ctx: ctx, service: c.service})
}

func (s *session) call(object dbus.ObjectPath, method string, args []any, results ...any) error {
	ctx, cancel := context.WithTimeout(s.ctx, callTimeout)
	defer cancel()
	return s.Object(busName, object).CallWithContext(ctx, method, 0, args...).Store(results...)
}

// Get returns the secret of username, or ErrNotFound. The desktop may ask the
// user to unlock the keyring.
func (c *Client) Get(username string) (string, error) {
	var value string
	err := c.with(func(s *session) error {
		items, err := s.find(username)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return ErrNotFound
		}
		if err := s.open(); err != nil {
			return err
		}
		if err := s.unlock(items[0]); err != nil {
			return err
		}
		var got secret
		if err := s.call(items[0], itemInterface+".GetSecret", []any{s.path}, &got); err != nil {
			return err
		}
		value = string(got.Value)
		return nil
	})
	return value, err
}

// Has reports whether there is an item for username. It unlocks nothing.
func (c *Client) Has(username string) (bool, error) {
	found := false
	err := c.with(func(s *session) error {
		items, err := s.find(username)
		found = len(items) > 0
		return err
	})
	return found, err
}

// Set stores value for username.
func (c *Client) Set(username, value string) error {
	return c.with(func(s *session) error {
		items, err := s.find(username)
		if err != nil {
			return err
		}
		if err := s.open(); err != nil {
			return err
		}
		content := secret{Session: s.path, Parameters: []byte{}, Value: []byte(value), ContentType: "text/plain"}
		if len(items) == 0 {
			return s.create(username, content)
		}
		if err := s.unlock(items[0]); err != nil {
			return err
		}
		if err := s.call(items[0], itemInterface+".SetSecret", []any{content}); err != nil {
			return err
		}
		return s.delete(items[1:])
	})
}

// Delete removes the items of username, if any.
func (c *Client) Delete(username string) error {
	return c.with(func(s *session) error {
		items, err := s.find(username)
		if err != nil {
			return err
		}
		return s.delete(items)
	})
}

// find returns the items of username in every collection, the one changed last
// first.
func (s *session) find(username string) ([]dbus.ObjectPath, error) {
	var unlocked, locked []dbus.ObjectPath
	query := map[string]string{"service": s.service, "username": username}
	if err := s.call(servicePath, serviceInterface+".SearchItems", []any{query}, &unlocked, &locked); err != nil {
		return nil, err
	}
	items := append(unlocked, locked...)
	if len(items) < 2 {
		return items, nil
	}
	newest, at := 0, uint64(0)
	for i, item := range items {
		var v dbus.Variant
		if err := s.call(item, "org.freedesktop.DBus.Properties.Get", []any{itemInterface, "Modified"}, &v); err != nil {
			return nil, err
		}
		if modified, _ := v.Value().(uint64); modified > at {
			newest, at = i, modified
		}
	}
	items[0], items[newest] = items[newest], items[0]
	return items, nil
}

// open starts a session, which secrets travel in. "plain" does not encrypt
// them: whoever can read the user's bus can ask for the secrets as well.
func (s *session) open() error {
	var output dbus.Variant
	return s.call(servicePath, serviceInterface+".OpenSession", []any{"plain", dbus.MakeVariant("")}, &output, &s.path)
}

func (s *session) create(username string, content secret) error {
	collection, err := s.defaultCollection()
	if err != nil {
		return err
	}
	if err := s.unlock(collection); err != nil {
		return err
	}
	properties := map[string]dbus.Variant{
		itemInterface + ".Label": dbus.MakeVariant(fmt.Sprintf("%s (%s)", s.service, username)),
		itemInterface + ".Attributes": dbus.MakeVariant(map[string]string{
			"service": s.service, "username": username, "target": "default", "application": "rust-keyring",
		}),
	}
	var item, prompt dbus.ObjectPath
	if err := s.call(collection, collectionInterface+".CreateItem", []any{properties, content, true}, &item, &prompt); err != nil {
		return err
	}
	_, err = s.prompt(prompt)
	return err
}

// defaultCollection returns the collection new items go to, creating it on a
// desktop that has none yet.
func (s *session) defaultCollection() (dbus.ObjectPath, error) {
	var collection, prompt dbus.ObjectPath
	if err := s.call(servicePath, serviceInterface+".ReadAlias", []any{"default"}, &collection); err != nil {
		return "", err
	}
	if collection != noObject && collection != "" {
		return collection, nil
	}
	properties := map[string]dbus.Variant{collectionInterface + ".Label": dbus.MakeVariant("Default")}
	if err := s.call(servicePath, serviceInterface+".CreateCollection", []any{properties, "default"}, &collection, &prompt); err != nil {
		return "", err
	}
	result, err := s.prompt(prompt)
	if err != nil {
		return "", err
	}
	if path, ok := result.Value().(dbus.ObjectPath); ok {
		collection = path
	}
	if collection == noObject {
		return "", errors.New("the keyring has no default collection")
	}
	return collection, nil
}

func (s *session) unlock(object dbus.ObjectPath) error {
	var unlocked []dbus.ObjectPath
	var prompt dbus.ObjectPath
	if err := s.call(servicePath, serviceInterface+".Unlock", []any{[]dbus.ObjectPath{object}}, &unlocked, &prompt); err != nil {
		return err
	}
	_, err := s.prompt(prompt)
	return err
}

func (s *session) delete(items []dbus.ObjectPath) error {
	for _, item := range items {
		var prompt dbus.ObjectPath
		if err := s.unlock(item); err != nil {
			return err
		}
		if err := s.call(item, itemInterface+".Delete", nil, &prompt); err != nil {
			return err
		}
		if _, err := s.prompt(prompt); err != nil {
			return err
		}
	}
	return nil
}

// prompt shows the dialog the service wants the user to answer, if any, and
// returns its result.
func (s *session) prompt(prompt dbus.ObjectPath) (dbus.Variant, error) {
	none := dbus.MakeVariant("")
	if prompt == noObject || prompt == "" {
		return none, nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, promptTimeout)
	defer cancel()
	match := []dbus.MatchOption{dbus.WithMatchObjectPath(prompt), dbus.WithMatchInterface(promptInterface)}
	if err := s.AddMatchSignalContext(ctx, match...); err != nil {
		return none, err
	}
	defer func() { _ = s.RemoveMatchSignal(match...) }()
	signals := make(chan *dbus.Signal, 8)
	s.Signal(signals)
	defer s.RemoveSignal(signals)
	if err := s.call(prompt, promptInterface+".Prompt", []any{""}); err != nil {
		return none, err
	}
	for {
		select {
		case <-ctx.Done():
			return none, ctx.Err()
		case signal, ok := <-signals:
			if !ok {
				return none, dbus.ErrClosed
			}
			if signal.Path != prompt || signal.Name != promptInterface+".Completed" {
				continue
			}
			var dismissed bool
			var result dbus.Variant
			if err := dbus.Store(signal.Body, &dismissed, &result); err != nil {
				return none, err
			}
			if dismissed {
				return none, errDismissed
			}
			return result, nil
		}
	}
}
