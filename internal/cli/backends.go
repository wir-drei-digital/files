package cli

import (
	"net/url"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/adapter/nextcloud"
	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/httpx"
)

// nextcloudLockout: Nextcloud blocks the address for every login after a
// dozen failed sign-ins within 30 minutes.
const nextcloudLockout = 30 * time.Minute

// openBackend is the production opener.
func openBackend(a *app, name string, acct *config.Account, st *copies.Store) (adapter.Adapter, error) {
	switch acct.Backend {
	case "nextcloud":
		if acct.Server == "" {
			return nil, errs.New(errs.Usage, "").Msg("%s", a.t("auth.need_server", name))
		}
		if acct.Login == "" {
			return nil, errs.New(errs.Auth, "not_connected")
		}
		signer, err := a.signer(name, acct)
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(acct.Server)
		if err != nil {
			return nil, errs.New(errs.Usage, "").Msg("the account's server is not a valid address")
		}
		c, err := httpx.New(httpx.Options{
			Base: acct.Server, Routes: nextcloud.Routes(u.Path, acct.Login),
			Signer: signer, Proxy: a.res.Mode == config.ModeProxy, AllowCustomBase: a.res.AllowCustomBase,
			Policy: httpx.Policy{StopOn401: true, LockoutOn429: nextcloudLockout},
			Store:  st, UserAgent: "files/" + Version,
		})
		if err != nil {
			return nil, err
		}
		return nextcloud.New(c, nextcloud.Options{User: acct.Login}), nil
	}
	return nil, errs.New(errs.Usage, "").Msg("%s", a.t("cli.backend_missing", acct.Backend))
}
