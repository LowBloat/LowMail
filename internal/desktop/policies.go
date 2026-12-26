package desktop

import (
	"github.com/LowBloat/LowMail/internal/ai"
	"github.com/LowBloat/LowMail/internal/dav"
	"github.com/LowBloat/LowMail/internal/secrets"
	"github.com/LowBloat/LowMail/internal/service"
)

// allow says what the app lets an account do beyond its mail servers. The
// computer is the user's own: servers on it or on the local network are fine.
func (a *App) allow(o *service.Options) {
	o.AI = ai.Policy{AllowPrivate: true, Keys: aiKeys{a.secrets}}
	o.DAV = dav.Policy{AllowPrivate: true}
}

// aiKeys keeps the assistant's API keys with the passwords, not in the
// database.
type aiKeys struct{ secrets secretStore }

func (k aiKeys) Get(owner string) (string, bool) { return k.secrets.Get(secrets.AIKeyID(owner)) }

func (k aiKeys) Set(owner, key string) error { return k.secrets.Set(secrets.AIKeyID(owner), key) }

func (k aiKeys) Forget(owner string) error {
	k.secrets.Forget(secrets.AIKeyID(owner))
	return nil
}
