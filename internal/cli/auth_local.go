//go:build !proxyonly

package cli

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/spf13/cobra"

	"github.com/wir-drei-digital/files/internal/auth"
	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/conn"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/httpx"
	"github.com/wir-drei-digital/files/internal/store"
)

// Seams for tests.
var (
	keychainFor = func() store.Keychain { return store.OSKeychain{} }
	loginPoll   = 2 * time.Second
	loginHTTP   *http.Client
	openBrowser = defaultOpenBrowser
)

func defaultOpenBrowser(u string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", u).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", u).Start()
	}
	return exec.Command("xdg-open", u).Start()
}

// credDir sits next to config.json.
func (a *app) credDir() string { return filepath.Join(filepath.Dir(a.res.Path), "credentials") }

func storageKind(acct *config.Account) string {
	if acct.Storage == "" {
		return store.StorageAuto
	}
	return acct.Storage
}

func (a *app) credStore(name string, acct *config.Account) (store.Store, error) {
	st, err := store.Open(storageKind(acct), a.credDir(), name, keychainFor())
	if err != nil {
		return nil, errs.New(errs.Auth, "not_connected").Msg("%s", a.t("auth.store_bad", err.Error()))
	}
	return st, nil
}

// credentialInfo tells, without touching the keychain, whether a credential
// is stored and in which kind of storage.
func (a *app) credentialInfo(name string, acct *config.Account) (string, bool) {
	kind, _, found := store.Describe(storageKind(acct), a.credDir(), name)
	return kind, found
}

// signer turns the stored credential into a signer for the HTTP layer.
func (a *app) signer(name string, acct *config.Account) (httpx.Signer, error) {
	if a.res.Mode == config.ModeProxy {
		return nil, nil
	}
	if _, found := a.credentialInfo(name, acct); !found {
		return nil, errs.New(errs.Auth, "not_connected")
	}
	st, err := a.credStore(name, acct)
	if err != nil {
		return nil, err
	}
	c, err := auth.Load(st)
	if err != nil {
		return nil, errs.New(errs.Auth, "reconnect_required").Msg("%s", a.t("auth.store_bad", err.Error()))
	}
	if c == nil {
		return nil, errs.New(errs.Auth, "not_connected")
	}
	// The credential goes only to the storage it was issued for: an account
	// whose server or login changed since the sign-in needs a new one.
	bound := c.Backend == acct.Backend
	if acct.Backend == "nextcloud" {
		bound = bound && auth.SameServer(c.Server, acct.Server) && (acct.Login == "" || auth.SameLogin(acct.Login, c.Login))
	}
	if !bound {
		return nil, errs.New(errs.Auth, "reconnect_required").Msg("%s", a.t("auth.other_server"))
	}
	switch acct.Backend {
	case "nextcloud":
		return auth.Basic{Login: c.Login, Secret: c.Secret}, nil
	case "kdrive":
		return auth.Bearer{Token: c.Secret}, nil
	}
	return nil, errs.New(errs.Usage, "").Msg("%s", a.t("cli.backend_missing", acct.Backend))
}

func (a *app) login(cmd *cobra.Command, name string, acct *config.Account, o loginOpts) error {
	ctx := cmd.Context()
	var cred auth.Credential
	switch acct.Backend {
	case "nextcloud":
		if acct.Server == "" {
			return errs.New(errs.Usage, "").Msg("%s", a.t("auth.need_server", name))
		}
		host, _ := a.hostname()
		if host == "" {
			host = "this computer"
		}
		fl := &auth.Flow{
			Server: acct.Server, HTTP: loginHTTP, UserAgent: "files CLI on " + host,
			AllowCustomBase: a.res.AllowCustomBase, Poll: loginPoll,
			Show: func(u string) {
				a.eprintf("%s\n", a.t("auth.open", acct.Server, u))
				if !o.noBrowser {
					_ = openBrowser(u)
				}
				a.eprintf("%s\n", a.t("auth.waiting"))
			},
		}
		c, err := fl.Nextcloud(ctx)
		if err != nil {
			return err
		}
		if acct.Login != "" && !auth.SameLogin(acct.Login, c.Login) {
			_ = auth.Revoke(ctx, loginHTTP, c.Server, c)
			return errs.New(errs.Refused, "other_account").
				With("configured", acct.Login).With("signed_in", c.Login).
				Msg("%s", a.t("auth.other_login", c.Login, acct.Login))
		}
		cred = c
	case "kdrive":
		if !o.tokenStdin {
			return errs.New(errs.Usage, "").Msg("%s", a.t("auth.need_token_stdin"))
		}
		tok, err := auth.ReadToken(a.stdin)
		if err != nil {
			return err
		}
		cred = auth.Credential{Backend: "kdrive", Secret: tok}
	case "sharepoint":
		return errs.New(errs.Refused, "not_yet")
	default:
		return errs.New(errs.Usage, "").Msg("%s", a.t("cli.backend_missing", acct.Backend))
	}
	st, err := a.credStore(name, acct)
	if err == nil {
		err = auth.Save(st, cred)
	}
	if err != nil {
		if acct.Backend == "nextcloud" {
			_ = auth.Revoke(ctx, loginHTTP, cred.Server, cred)
		}
		return errs.New(errs.Auth, "not_connected").Msg("%s", a.t("auth.store_bad", err.Error()))
	}
	if acct.Login == "" && cred.Login != "" {
		acct.Login = cred.Login
		if err := config.Save(a.res.Path, a.res.File); err != nil {
			return err
		}
	}
	// A sign-in lifts a stop after a rejected sign-in; a lockout or throttle
	// of the storage stays until it ends.
	cs := &copies.Store{Root: a.res.CopiesRoot(name, acct), Account: name}
	if st := conn.Load(cs, time.Now()); st.State != conn.Lockout && st.State != conn.Throttle {
		_ = conn.Save(cs, conn.State{State: conn.Connected})
	}
	fellBack := false
	if fb, ok := st.(interface{ FellBack() bool }); ok {
		fellBack = fb.FellBack()
	}
	if wantJSON(cmd) {
		return a.printJSON(map[string]any{"account": name, "backend": acct.Backend, "login": cred.Login, "storage": st.Kind()})
	}
	who := cred.Login
	if who == "" {
		who = name
	}
	a.println("%s", a.t("auth.signed_in", name, who, st.Kind()))
	if fellBack {
		a.println("%s", a.t("auth.file_fallback", st.Location()))
	}
	return nil
}

func (a *app) logout(cmd *cobra.Command, name string, acct *config.Account) error {
	ctx := cmd.Context()
	msg := "auth.signed_out"
	if _, found := a.credentialInfo(name, acct); !found {
		msg = "auth.nothing"
	} else {
		st, err := a.credStore(name, acct)
		if err != nil {
			return err
		}
		c, err := auth.Load(st)
		if err == nil && c != nil {
			switch acct.Backend {
			case "nextcloud":
				cs := &copies.Store{Root: a.res.CopiesRoot(name, acct), Account: name}
				switch conn.Load(cs, time.Now()).State {
				case conn.Stopped:
					// The storage rejected this password already; sending it
					// again only counts as one more failed attempt.
					msg = "auth.signed_out_stopped"
				case conn.Lockout, conn.Throttle:
					msg = "auth.signed_out_blocked"
				default:
					if err := auth.Revoke(ctx, loginHTTP, c.Server, *c); err != nil {
						// Sign out here anyway: a server that is gone must not
						// keep its credential on this computer for ever.
						msg = "auth.signed_out_unrevoked"
					}
				}
			case "kdrive":
				msg = "auth.signed_out_kdrive"
			}
		}
		if err := store.Purge(a.credDir(), name, keychainFor()); err != nil {
			return err
		}
	}
	if wantJSON(cmd) {
		return a.printJSON(map[string]any{"account": name, "result": map[bool]string{true: "nothing", false: "ok"}[msg == "auth.nothing"]})
	}
	a.println("%s", a.t(msg, name))
	return nil
}
