package secretservice

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// fakeService is a D-Bus daemon with a Secret Service on it: what a desktop
// offers, for one connection at a time.
type fakeService struct {
	t      *testing.T
	items  map[dbus.ObjectPath]*fakeItem
	next   int
	noHome bool // no default collection yet
	// The collection is locked: prompts unlock it, unless dismissed.
	locked   bool
	dismiss  bool
	prompted int
	// Calls refused because the object was locked or the session unknown.
	refused []string
}

type fakeItem struct {
	attributes map[string]string
	secret     secret
	modified   uint64
}

const (
	collectionPath = dbus.ObjectPath("/org/freedesktop/secrets/collection/login")
	sessionPath    = dbus.ObjectPath("/org/freedesktop/secrets/session/1")
	promptPath     = dbus.ObjectPath("/org/freedesktop/secrets/prompt/1")
)

func newFake(t *testing.T) (*Client, *fakeService) {
	f := &fakeService{t: t, items: map[dbus.ObjectPath]*fakeItem{}}
	return &Client{service: "LowMail", connect: f.connect}, f
}

func (f *fakeService) add(attributes map[string]string, value string, modified uint64) dbus.ObjectPath {
	f.next++
	path := dbus.ObjectPath(fmt.Sprintf("%s/%d", collectionPath, f.next))
	f.items[path] = &fakeItem{attributes: attributes, secret: secret{Value: []byte(value), Parameters: []byte{}}, modified: modified}
	return path
}

func (f *fakeService) connect(ctx context.Context) (*dbus.Conn, error) {
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() { defer close(done); f.serve(server) }()
	f.t.Cleanup(func() { client.Close(); <-done })
	conn, err := dbus.NewConn(client, dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	if err := conn.Auth([]dbus.Auth{dbus.AuthAnonymous()}); err != nil {
		return nil, err
	}
	return conn, conn.Hello()
}

func (f *fakeService) serve(conn net.Conn) {
	defer conn.Close()
	in := bufio.NewReader(conn)
	_, _ = in.ReadByte()
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		switch line = strings.TrimSpace(line); {
		case line == "BEGIN":
			f.messages(conn, in)
			return
		case line == "AUTH":
			fmt.Fprint(conn, "REJECTED ANONYMOUS\r\n")
		case strings.HasPrefix(line, "AUTH ANONYMOUS"):
			fmt.Fprint(conn, "OK 0123456789abcdef0123456789abcdef\r\n")
		default:
			fmt.Fprint(conn, "ERROR\r\n")
		}
	}
}

func (f *fakeService) messages(conn net.Conn, in *bufio.Reader) {
	for {
		m, err := dbus.DecodeMessage(in)
		if err != nil {
			return
		}
		path, _ := m.Headers[dbus.FieldPath].Value().(dbus.ObjectPath)
		face, _ := m.Headers[dbus.FieldInterface].Value().(string)
		member, _ := m.Headers[dbus.FieldMember].Value().(string)
		body, failed, signals := f.answer(path, face+"."+member, m.Body)
		reply := &dbus.Message{Type: dbus.TypeMethodReply, Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldReplySerial: dbus.MakeVariant(m.Serial()),
		}, Body: body}
		if failed != "" {
			f.refused = append(f.refused, member+": "+failed)
			reply.Type = dbus.TypeError
			reply.Headers[dbus.FieldErrorName] = dbus.MakeVariant("org.freedesktop.Secret.Error." + failed)
		}
		for _, out := range append([]*dbus.Message{reply}, signals...) {
			if len(out.Body) > 0 {
				out.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(out.Body...))
			}
			if err := out.EncodeTo(conn, binary.LittleEndian); err != nil {
				return
			}
		}
	}
}

func (f *fakeService) answer(path dbus.ObjectPath, method string, args []any) (body []any, failed string, signals []*dbus.Message) {
	item := f.items[path]
	reply := func(values ...any) ([]any, string, []*dbus.Message) { return values, "", nil }
	refuse := func(name string) ([]any, string, []*dbus.Message) { return nil, name, nil }
	switch method {
	case "org.freedesktop.DBus.Hello":
		return reply(":1.1")
	case "org.freedesktop.DBus.AddMatch", "org.freedesktop.DBus.RemoveMatch":
		return reply()
	case serviceInterface + ".OpenSession":
		return reply(dbus.MakeVariant(""), sessionPath)
	case serviceInterface + ".SearchItems":
		found := []dbus.ObjectPath{}
		for _, p := range slices.Sorted(maps.Keys(f.items)) {
			match := true
			for k, v := range args[0].(map[string]string) {
				match = match && f.items[p].attributes[k] == v
			}
			if match {
				found = append(found, p)
			}
		}
		if f.locked {
			return reply([]dbus.ObjectPath{}, found)
		}
		return reply(found, []dbus.ObjectPath{})
	case serviceInterface + ".ReadAlias":
		if f.noHome {
			return reply(noObject)
		}
		return reply(collectionPath)
	case serviceInterface + ".CreateCollection":
		if args[1] != "default" {
			return refuse("Alias")
		}
		return reply(noObject, promptPath)
	case serviceInterface + ".Unlock":
		if f.locked {
			return reply([]dbus.ObjectPath{}, promptPath)
		}
		return reply(args[0], noObject)
	case promptInterface + ".Prompt":
		f.prompted++
		result := dbus.MakeVariant([]dbus.ObjectPath{collectionPath})
		if f.noHome {
			result = dbus.MakeVariant(collectionPath)
		}
		if !f.dismiss {
			f.locked, f.noHome = false, false
		}
		completed := func(p dbus.ObjectPath, dismissed bool) *dbus.Message {
			return &dbus.Message{Type: dbus.TypeSignal, Headers: map[dbus.HeaderField]dbus.Variant{
				dbus.FieldPath:      dbus.MakeVariant(p),
				dbus.FieldInterface: dbus.MakeVariant(promptInterface),
				dbus.FieldMember:    dbus.MakeVariant("Completed"),
				dbus.FieldSender:    dbus.MakeVariant(":1.2"),
			}, Body: []any{dismissed, result}}
		}
		// Another program's prompt ends first.
		return nil, "", []*dbus.Message{completed("/other", !f.dismiss), completed(path, f.dismiss)}
	case collectionInterface + ".CreateItem":
		if f.locked || path != collectionPath {
			return refuse("IsLocked")
		}
		properties := args[0].(map[string]dbus.Variant)
		p := f.add(properties[itemInterface+".Attributes"].Value().(map[string]string), "", 100)
		if err := dbus.Store([]any{args[1]}, &f.items[p].secret); err != nil {
			f.t.Error(err)
		}
		return reply(p, noObject)
	}
	switch {
	case item == nil:
		return refuse("NoSuchObject")
	case method == "org.freedesktop.DBus.Properties.Get" && args[1] == "Modified":
		return reply(dbus.MakeVariant(item.modified))
	case f.locked:
		return refuse("IsLocked")
	case method == itemInterface+".GetSecret" && args[0] == sessionPath:
		s := item.secret
		s.Session = sessionPath
		return reply(s)
	case method == itemInterface+".SetSecret":
		if err := dbus.Store(args, &item.secret); err != nil {
			f.t.Error(err)
		}
		item.modified = 100
		return reply()
	case method == itemInterface+".Delete":
		delete(f.items, path)
		return reply(noObject)
	}
	return refuse("UnknownMethod")
}

// What Rust's keyring wrote in the versions up to 0.3.0.
func tauriItem(username string) map[string]string {
	return map[string]string{"service": "LowMail", "username": username, "target": "default", "application": "rust-keyring"}
}

func TestRoundTrip(t *testing.T) {
	c, f := newFake(t)
	if _, err := c.Get("id"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	if ok, err := c.Has("id"); ok || err != nil {
		t.Fatalf("has: %v, %v", ok, err)
	}
	for _, want := range []string{"secret", "ação ✓\n", "", strings.Repeat("long ", 2000)} {
		if err := c.Set("id", want); err != nil {
			t.Fatal(err)
		}
		if got, err := c.Get("id"); err != nil || got != want {
			t.Fatalf("got %.20q, %v; want %.20q", got, err, want)
		}
	}
	if len(f.items) != 1 {
		t.Fatalf("%d items", len(f.items))
	}
	for _, item := range f.items {
		if !maps.Equal(item.attributes, tauriItem("id")) || item.secret.ContentType != "text/plain" || item.secret.Session != sessionPath {
			t.Errorf("item %+v", item)
		}
	}
	if err := c.Set("other", "x"); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete("id"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := c.Has("id"); ok {
		t.Error("still there")
	}
	if got, err := c.Get("other"); err != nil || got != "x" {
		t.Errorf("the other item: %q, %v", got, err)
	}
	if err := c.Delete("id"); err != nil {
		t.Errorf("deleting nothing: %v", err)
	}
	if f.prompted != 0 || len(f.refused) != 0 {
		t.Errorf("%d prompts, refused %q", f.prompted, f.refused)
	}
}

func TestItemsOfTheTauriBuilds(t *testing.T) {
	c, f := newFake(t)
	path := f.add(tauriItem("id"), "from 0.3.0", 5)
	if got, err := c.Get("id"); err != nil || got != "from 0.3.0" {
		t.Fatalf("got %q, %v", got, err)
	}
	// Changed in place: a second item would hide one of the two.
	if err := c.Set("id", "new"); err != nil {
		t.Fatal(err)
	}
	if len(f.items) != 1 || string(f.items[path].secret.Value) != "new" {
		t.Fatalf("%d items", len(f.items))
	}
}

func TestDuplicates(t *testing.T) {
	c, f := newFake(t)
	f.add(map[string]string{"service": "LowMail", "username": "id"}, "older", 5)
	newest := f.add(tauriItem("id"), "newest", 9)
	f.add(tauriItem("id"), "old", 7)
	if got, err := c.Get("id"); err != nil || got != "newest" {
		t.Fatalf("got %q, %v", got, err)
	}
	if err := c.Set("id", "x"); err != nil {
		t.Fatal(err)
	}
	if len(f.items) != 1 || f.items[newest] == nil {
		t.Fatalf("%d items left", len(f.items))
	}
}

func TestLocked(t *testing.T) {
	c, f := newFake(t)
	f.add(tauriItem("id"), "secret", 5)
	f.locked = true
	if ok, err := c.Has("id"); !ok || err != nil || f.prompted != 0 {
		t.Fatalf("has: %v, %v, %d prompts", ok, err, f.prompted)
	}
	f.dismiss = true
	if got, err := c.Get("id"); !errors.Is(err, errDismissed) {
		t.Fatalf("dismissed: %q, %v", got, err)
	}
	if err := c.Set("other", "x"); !errors.Is(err, errDismissed) {
		t.Fatalf("dismissed: %v", err)
	}
	f.dismiss = false
	if got, err := c.Get("id"); err != nil || got != "secret" || f.prompted != 3 {
		t.Fatalf("unlocked: %q, %v, %d prompts", got, err, f.prompted)
	}
	if len(f.refused) != 0 {
		t.Errorf("refused %q", f.refused)
	}
}

// A desktop where nothing was ever saved.
func TestFirstCollection(t *testing.T) {
	c, f := newFake(t)
	f.noHome = true
	if err := c.Set("id", "x"); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Get("id"); err != nil || got != "x" || f.prompted != 1 {
		t.Fatalf("got %q, %v, %d prompts", got, err, f.prompted)
	}
}

func TestNoService(t *testing.T) {
	c := &Client{service: "LowMail", connect: func(context.Context) (*dbus.Conn, error) { return nil, errors.New("no bus") }}
	if _, err := c.Get("id"); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}
