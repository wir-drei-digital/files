package cli

import (
	"bufio"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/conn"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
)

// localOnly refuses sign-in and setup outside local mode.
func (a *app) localOnly() error {
	if proxyOnlyBuild {
		return errs.New(errs.Refused, "proxyonly_build")
	}
	if a.res.Mode == config.ModeProxy {
		return errs.New(errs.Refused, "proxy_mode")
	}
	return nil
}

type loginOpts struct {
	tokenStdin bool
	noBrowser  bool
	via        string
}

func (a *app) authCommand() *cobra.Command {
	c := &cobra.Command{Use: "auth", Short: "Sign in, sign out, sign-in state", RunE: a.groupRunE}
	c.AddCommand(&cobra.Command{
		Use: "status", Short: "Mode, account and connection state (no network)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return a.authStatus(cmd) },
	})
	login := &cobra.Command{
		Use:   "login",
		Short: "Sign in (people only; Nextcloud opens the browser, kDrive reads a token from stdin)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.localOnly(); err != nil {
				return err
			}
			name, acct, err := a.res.Pick(flagString(cmd, "account"), a.getenv("FILES_ACCOUNT"))
			if err != nil {
				return a.configErr(err)
			}
			return a.login(cmd, name, acct, loginOpts{
				tokenStdin: flagBool(cmd, "token-stdin"), noBrowser: flagBool(cmd, "no-browser"), via: flagString(cmd, "via"),
			})
		},
	}
	login.Flags().Bool("token-stdin", false, "read the token from stdin (kDrive)")
	login.Flags().Bool("no-browser", false, "print the address instead of opening the browser")
	login.Flags().String("via", "", "SharePoint: sign in through m365 or own")
	c.AddCommand(login)
	c.AddCommand(&cobra.Command{
		Use: "logout", Short: "Revoke where the storage allows it and delete the stored credential", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.localOnly(); err != nil {
				return err
			}
			name, acct, err := a.res.Pick(flagString(cmd, "account"), a.getenv("FILES_ACCOUNT"))
			if err != nil {
				return a.configErr(err)
			}
			return a.logout(cmd, name, acct)
		},
	})
	return c
}

type authRow struct {
	Account    string `json:"account"`
	Backend    string `json:"backend"`
	Mode       string `json:"mode"`
	SignIn     string `json:"sign_in,omitempty"`
	Storage    string `json:"storage,omitempty"`
	Connection string `json:"connection"`
}

// authStatus reads only local state: the stored credential's kind, the
// remembered connection state and, in proxy mode, the revision.
func (a *app) authStatus(cmd *cobra.Command) error {
	var rows []authRow
	now := time.Now()
	if a.now != nil {
		now = a.now()
	}
	for _, n := range a.res.File.Names() {
		acct := a.res.File.Accounts[n]
		r := authRow{Account: n, Backend: acct.Backend, Mode: a.res.Mode}
		if acct.Backend == "sharepoint" {
			r.SignIn = acct.Auth
		}
		cs := &copies.Store{Root: a.res.CopiesRoot(n, acct), Account: n}
		if a.res.Mode == config.ModeProxy {
			r.Connection = conn.Effective(cs, true, now).State
			if !a.res.Connected(acct) {
				r.Connection = conn.NotConnected
			}
		} else {
			kind, found := a.credentialInfo(n, acct)
			switch {
			case acct.Backend == "sharepoint" && acct.Auth == "m365":
				r.Connection = conn.Effective(cs, false, now).State
			case !found:
				r.Connection = conn.NotConnected
			default:
				r.Storage = kind
				r.Connection = conn.Effective(cs, false, now).State
			}
		}
		rows = append(rows, r)
	}
	if wantJSON(cmd) {
		return a.printJSON(map[string]any{"mode": a.res.Mode, "proxyonly": proxyOnlyBuild, "accounts": rows})
	}
	a.println("mode: %s", a.res.Mode)
	for _, r := range rows {
		extra := ""
		if r.SignIn != "" {
			extra += " via " + r.SignIn
		}
		if r.Storage != "" {
			extra += " (" + r.Storage + ")"
		}
		a.println("  %-12s %-10s %s%s", r.Account, r.Backend, r.Connection, extra)
	}
	return nil
}

var accountName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// initCommand sets up one account interactively.
func (a *app) initCommand() *cobra.Command {
	return &cobra.Command{
		Use: "init", Short: "Set up an account interactively (needs a terminal)", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := a.localOnly(); err != nil {
				return err
			}
			if !a.isTerminal() {
				return errs.New(errs.Usage, "").Msg("%s", a.t("init.need_terminal"))
			}
			in := bufio.NewReader(a.stdin)
			ask := func(key, def string, args ...any) string {
				q := a.t(key, args...)
				if def != "" {
					q += " [" + def + "]"
				}
				a.eprintf("%s: ", q)
				line, _ := in.ReadString('\n')
				if v := strings.TrimSpace(line); v != "" {
					return v
				}
				return def
			}
			name := ask("init.name", "")
			if !accountName.MatchString(name) {
				return errs.New(errs.Usage, "").Msg("%s", a.t("init.bad_name"))
			}
			acct := &config.Account{Backend: ask("init.backend", "nextcloud")}
			switch acct.Backend {
			case "nextcloud":
				acct.Server = strings.TrimSuffix(ask("init.server", ""), "/")
				if !strings.HasPrefix(acct.Server, "https://") && !(a.res.AllowCustomBase && strings.HasPrefix(acct.Server, "http://")) {
					return errs.New(errs.Usage, "").Msg("%s", a.t("init.bad_server"))
				}
				acct.Login = ask("init.login", "")
			case "kdrive":
			case "sharepoint":
				acct.Login = ask("init.login", "")
			default:
				return errs.New(errs.Usage, "").Msg("%s", a.t("init.bad_backend"))
			}
			if c := ask("init.copies", "~/Files/"+name); c != "~/Files/"+name {
				acct.Copies = c
			}
			if _, taken := a.res.File.Accounts[name]; taken {
				return errs.New(errs.Usage, "").Msg("%s", a.t("init.taken", name))
			}
			a.res.File.Accounts[name] = acct
			if a.res.File.DefaultAccount == "" {
				a.res.File.DefaultAccount = name
			}
			if err := config.Save(a.res.Path, a.res.File); err != nil {
				return err
			}
			a.eprintf("%s\n", a.t("init.saved", name, a.res.Path))
			switch acct.Backend {
			case "kdrive":
				a.eprintf("%s\n", a.t("init.kdrive_next", name))
				return nil
			case "sharepoint":
				a.eprintf("%s\n", a.t("init.sharepoint_next"))
				return nil
			}
			if yes := strings.ToLower(ask("init.sign_in_now", "y")); yes != "y" && yes != "j" && yes != "yes" && yes != "ja" {
				return nil
			}
			return a.login(cmd, name, acct, loginOpts{})
		},
	}
}

func (a *app) eprintf(format string, args ...any) {
	fmt.Fprintf(a.stderr, format, args...)
}
