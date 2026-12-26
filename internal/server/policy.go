package server

import (
	"errors"
	"fmt"

	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/netx"
)

// aiPolicyFromEnv is what the AI assistant may do on this server:
// LOWMAIL_AI=off hides it, LOWMAIL_AI_PRIVATE_URLS=1 lets users point it at
// private addresses and plain http, and LOWMAIL_AI_PROVIDER (anthropic or
// openai) with LOWMAIL_AI_API_KEY, LOWMAIL_AI_MODEL and LOWMAIL_AI_BASE_URL
// offers the server's own provider, which users can choose without a key.
func aiPolicyFromEnv() (p ai.Policy, err error) {
	p = ai.Policy{Off: !flagOr("AI", true), AllowPrivate: flagOr("AI_PRIVATE_URLS", false)}
	provider := netx.LowerASCII(env("AI_PROVIDER"))
	if provider == "" {
		return p, nil
	}
	shared := &ai.SharedProvider{BaseURL: env("AI_BASE_URL"), Model: env("AI_MODEL"), APIKey: env("AI_API_KEY")}
	switch provider {
	case "anthropic":
		shared.Kind = ai.Anthropic
	case "openai":
		shared.Kind = ai.OpenAI
	default:
		return p, fmt.Errorf("LOWMAIL_AI_PROVIDER must be anthropic or openai, not %s", provider)
	}
	if shared.Kind == ai.OpenAI && shared.BaseURL == "" {
		return p, errors.New("LOWMAIL_AI_BASE_URL is needed with LOWMAIL_AI_PROVIDER=openai")
	}
	if shared.BaseURL != "" {
		if _, err := ai.CheckURL(shared.BaseURL, true); err != nil {
			return p, fmt.Errorf("LOWMAIL_AI_BASE_URL: %w", err)
		}
	}
	if shared.Kind == ai.Anthropic && shared.APIKey == "" {
		return p, errors.New("LOWMAIL_AI_API_KEY is needed with LOWMAIL_AI_PROVIDER=anthropic")
	}
	p.Shared = shared
	return p, nil
}

// davPolicyFromEnv is about calendars and contacts on this server:
// LOWMAIL_DAV=off hides them, LOWMAIL_DAV_URL offers a CalDAV/CardDAV server
// (users sign in to it with their mail password; sync is then on unless they
// turn it off; it may be a private address), and LOWMAIL_DAV_PRIVATE_URLS=1
// lets users name private addresses and plain http themselves.
func davPolicyFromEnv() (p dav.Policy, err error) {
	p = dav.Policy{Off: !flagOr("DAV", true), AllowPrivate: flagOr("DAV_PRIVATE_URLS", false), ServerURL: env("DAV_URL")}
	if p.ServerURL != "" {
		if _, err := dav.ParseURL(p.ServerURL, true); err != nil {
			return p, fmt.Errorf("LOWMAIL_DAV_URL: %w", err)
		}
	}
	return p, nil
}
