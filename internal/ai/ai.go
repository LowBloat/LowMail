// Package ai is the engine side of the optional assistant: summaries, reply
// drafts, rewrites and searches in the user's words, each started by the
// user and sent to the provider they configured (Anthropic, or any
// OpenAI-compatible endpoint such as a local model) or to the one the web
// server's admin offers. Off until the user turns it on.
//
// It has the settings and where keys go, the texts the model is asked with
// (Task) and the requests to the providers (Complete). Which mail a task
// reads, and handing the answer to the interface piece by piece, is up to
// the account's client. Nothing the model writes is acted on: the interface
// shows it as text for the user to review, insert or run.
//
// API keys are never returned to the interface nor printed by the types
// here.
package ai

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LowBloat/LowMail/internal/apperr"
	"github.com/LowBloat/LowMail/internal/store"
)

// Keys of the owner's values in the store.
const (
	keyValue = "aiKey"
	// keyForValue is where the saved key may be sent (see destination).
	keyForValue   = "aiKeyFor"
	settingsValue = "ai"
)

// KeyStore is where API keys are kept.
type KeyStore interface {
	Get(owner string) (key string, ok bool)
	Set(owner, key string) error
	Forget(owner string) error
}

// storeKeys keeps them in the engine's store, as web servers do.
type storeKeys struct{ store *store.Store }

func (k storeKeys) Get(owner string) (string, bool) {
	key, ok, err := k.store.Value[string](owner, keyValue)
	return key, ok && err == nil && key != ""
}

func (k storeKeys) Set(owner, key string) error { return k.store.SetValue(owner, keyValue, key) }

func (k storeKeys) Forget(owner string) error { return k.store.SetValue(owner, keyValue, nil) }

// SharedProvider is one that the web server's admin configured
// (LOWMAIL_AI_*), which users can choose without a key of their own.
type SharedProvider struct {
	Kind ProviderKind
	// BaseURL may be empty for Anthropic.
	BaseURL string
	// Model may be empty: DefaultModel.
	Model  string
	APIKey string `json:"-"`
}

// String leaves the key out.
func (p SharedProvider) String() string {
	return fmt.Sprintf("SharedProvider{%s %s %q}", p.Kind, p.BaseURL, p.Model)
}

func (p SharedProvider) GoString() string { return p.String() }

// Policy is what the shell allows. The zero value is the web server's
// default: public HTTPS addresses only, keys in the store.
type Policy struct {
	// Off: there is no assistant here (LOWMAIL_AI=off on a web server).
	Off bool
	// AllowPrivate lets users point it at private and loopback addresses and
	// plain http (a model on the same machine): the desktop, or a web server
	// with LOWMAIL_AI_PRIVATE_URLS.
	AllowPrivate bool
	// Shared is the server's own provider, if it offers one.
	Shared *SharedProvider
	// Keys is where keys are kept; nil: the engine's store.
	Keys KeyStore
}

func (p *Policy) keys(s *store.Store) KeyStore {
	if p.Keys != nil {
		return p.Keys
	}
	return storeKeys{s}
}

// Choice is the provider a user chose.
type Choice uint8

const (
	ChooseAnthropic Choice = iota
	ChooseOpenAI
	// ChooseServer is the provider the web server's admin offers.
	ChooseServer
)

var choiceNames = []string{"anthropic", "openai", "server"}

func (c Choice) String() string                { return enumName(choiceNames, c) }
func (c Choice) MarshalText() ([]byte, error)  { return []byte(c.String()), nil }
func (c *Choice) UnmarshalText(b []byte) error { return setEnum(c, choiceNames, b) }

func enumName[T ~uint8](names []string, v T) string {
	if int(v) < len(names) {
		return names[v]
	}
	return fmt.Sprint(uint8(v))
}

func setEnum[T ~uint8](to *T, names []string, text []byte) error {
	for i, name := range names {
		if name == string(text) {
			*to = T(i)
			return nil
		}
	}
	return fmt.Errorf("unknown value %q", text)
}

// Settings are the user's choices; never the key.
type Settings struct {
	Enabled  bool   `json:"enabled"`
	Provider Choice `json:"provider"`
	// Model may be empty for Anthropic: DefaultModel.
	Model string `json:"model"`
	// BaseURL may be empty for Anthropic: AnthropicURL. OpenAI-compatible
	// endpoints need one.
	BaseURL string `json:"baseUrl"`
}

func load(s *store.Store, owner string) Settings {
	settings, _, _ := s.Value[Settings](owner, settingsValue)
	return settings
}

// ServerOffer is the shared provider, as users see it.
type ServerOffer struct {
	Provider ProviderKind `json:"provider"`
	Model    string       `json:"model"`
}

// View is what the interface sees: the settings, whether a key is saved
// (never the key) and what this shell allows.
type View struct {
	Available bool `json:"available"`
	Settings
	KeySaved     bool         `json:"keySaved"`
	Server       *ServerOffer `json:"server"`
	AllowPrivate bool         `json:"allowPrivate"`
	DefaultModel string       `json:"defaultModel"`
}

// Get is an owner's View (ai.get).
func Get(s *store.Store, owner string, policy Policy) View {
	settings := load(s, owner)
	_, saved := keyFor(s, owner, policy, settings)
	v := View{
		Available: !policy.Off, Settings: settings, KeySaved: saved,
		AllowPrivate: policy.AllowPrivate, DefaultModel: DefaultModel,
	}
	if p := policy.Shared; p != nil {
		v.Server = &ServerOffer{p.Kind, p.Model}
	}
	return v
}

// destination is where the user's own key goes with these settings: the
// provider and its address. False for the server's provider, which uses the
// admin's key.
func destination(s Settings) (string, bool) {
	switch s.Provider {
	case ChooseAnthropic:
		return "anthropic " + orAnthropic(s.BaseURL), true
	case ChooseOpenAI:
		return "openai " + s.BaseURL, true
	}
	return "", false
}

func orAnthropic(base string) string {
	if base == "" {
		return AnthropicURL
	}
	return base
}

// keyFor is the saved key, only if it was saved for where these settings
// send it: a key typed for one provider never goes to another address.
func keyFor(s *store.Store, owner string, policy Policy, settings Settings) (string, bool) {
	to, ok := destination(settings)
	if !ok {
		return "", false
	}
	if savedFor, ok, _ := s.Value[string](owner, keyForValue); !ok || savedFor != to {
		return "", false
	}
	return policy.keys(s).Get(owner)
}

// SaveRequest are the parameters of ai.save.
type SaveRequest struct {
	Settings Settings
	// APIKey is a new key; empty keeps the saved one.
	APIKey    string `json:"-"`
	RemoveKey bool
}

func (r *SaveRequest) UnmarshalJSON(b []byte) error {
	var v struct {
		Settings  *Settings `json:"settings"`
		APIKey    string    `json:"apiKey"`
		RemoveKey bool      `json:"removeKey"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	if v.Settings == nil {
		return errors.New("settings are missing")
	}
	*r = SaveRequest{Settings: *v.Settings, APIKey: v.APIKey, RemoveKey: v.RemoveKey}
	return nil
}

// String leaves the key out.
func (r SaveRequest) String() string {
	return fmt.Sprintf("SaveRequest{%+v APIKey:%s RemoveKey:%v}", r.Settings, hidden(r.APIKey), r.RemoveKey)
}

func (r SaveRequest) GoString() string { return r.String() }

func hidden(key string) string {
	if key == "" {
		return ""
	}
	return "[hidden]"
}

var errOff = apperr.NewUnsupported("The AI assistant is off on this server.")

// Save keeps the settings and, when given, a new key or none, after checking
// that they can work.
func Save(s *store.Store, owner string, policy Policy, request SaveRequest) (View, error) {
	settings, key, err := request.checked(policy)
	if err != nil {
		return View{}, err
	}
	to, own := destination(settings)
	// A new key is for the provider chosen with it; the saved one stays only
	// while the provider and address it was saved for do.
	var hasKey bool
	switch {
	case request.RemoveKey || !own:
	case key != "":
		hasKey = true
	default:
		_, hasKey = keyFor(s, owner, policy, settings)
	}
	if settings.Enabled {
		if err := settings.complete(policy, hasKey); err != nil {
			return View{}, err
		}
	}
	keys := policy.keys(s)
	forget := func() error {
		if err := keys.Forget(owner); err != nil {
			return err
		}
		return s.SetValue(owner, keyForValue, nil)
	}
	switch {
	case request.RemoveKey:
		err = forget()
	case key != "" && own:
		if err = keys.Set(owner, key); err == nil {
			err = s.SetValue(owner, keyForValue, to)
		}
	case own && !hasKey:
		// Another provider or address: the old key is not sent there.
		if _, old := keys.Get(owner); old {
			err = forget()
		}
	}
	if err == nil {
		err = s.SetValue(owner, settingsValue, settings)
	}
	if err != nil {
		return View{}, err
	}
	return Get(s, owner, policy), nil
}

// checked are the settings and the key as they are kept.
func (r SaveRequest) checked(policy Policy) (Settings, string, error) {
	if policy.Off {
		return Settings{}, "", errOff
	}
	settings := r.Settings
	settings.Model = strings.TrimSpace(settings.Model)
	if utf8.RuneCountInString(settings.Model) > 200 || strings.ContainsFunc(settings.Model, unicode.IsControl) {
		return Settings{}, "", apperr.NewInvalid("Enter a valid model name.")
	}
	settings.BaseURL = strings.TrimSpace(settings.BaseURL)
	if settings.BaseURL != "" {
		u, err := CheckURL(settings.BaseURL, policy.AllowPrivate)
		if err != nil {
			return Settings{}, "", err
		}
		settings.BaseURL = strings.TrimRight(u.String(), "/")
	}
	key := strings.TrimSpace(r.APIKey)
	if len(key) > 1000 || strings.ContainsFunc(key, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) {
		return Settings{}, "", apperr.NewInvalid("That does not look like an API key.")
	}
	return settings, key, nil
}

// complete checks that nothing is missing to turn the assistant on.
func (s Settings) complete(policy Policy, hasKey bool) error {
	switch {
	case s.Provider == ChooseServer && policy.Shared == nil:
		return apperr.NewInvalid("This server offers no AI provider.")
	case s.Provider == ChooseAnthropic && !hasKey:
		return apperr.NewInvalid("Enter the API key of your Anthropic account.")
	case s.Provider == ChooseOpenAI && s.BaseURL == "":
		return apperr.NewInvalid("Enter the address of the OpenAI-compatible endpoint.")
	case s.Provider == ChooseOpenAI && s.Model == "":
		return apperr.NewInvalid("Enter the model's name.")
	}
	return nil
}

// EndpointFor is where an owner's requests go with the saved settings.
func EndpointFor(s *store.Store, owner string, policy Policy) (*Endpoint, error) {
	if policy.Off {
		return nil, errOff
	}
	settings := load(s, owner)
	if !settings.Enabled {
		return nil, apperr.NewInvalid("Turn the AI assistant on in Settings first.")
	}
	e := Endpoint{Kind: Anthropic, Model: settings.Model, AllowPrivate: policy.AllowPrivate}
	base := settings.BaseURL
	var hasKey bool
	switch settings.Provider {
	case ChooseServer:
		p := policy.Shared
		if p == nil {
			return nil, apperr.NewInvalid("This server no longer offers an AI provider.")
		}
		// The admin chose the address: it may be on the server's network.
		e = Endpoint{Kind: p.Kind, Model: p.Model, APIKey: p.APIKey, AllowPrivate: true}
		base = p.BaseURL
	case ChooseAnthropic:
		if e.APIKey, hasKey = keyFor(s, owner, policy, settings); !hasKey {
			return nil, apperr.NewInvalid("Enter the API key of your Anthropic account in Settings.")
		}
	case ChooseOpenAI:
		if settings.BaseURL == "" || settings.Model == "" {
			return nil, apperr.NewInvalid("Enter the endpoint's address and model in Settings.")
		}
		e.Kind = OpenAI
		e.APIKey, _ = keyFor(s, owner, policy, settings)
	}
	if e.Kind == Anthropic {
		base = orAnthropic(base)
	}
	if e.Model == "" {
		e.Model = DefaultModel
	}
	var err error
	if e.BaseURL, err = CheckURL(base, e.AllowPrivate); err != nil {
		return nil, err
	}
	return &e, nil
}
