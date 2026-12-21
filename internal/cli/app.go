// Package cli builds the files command tree.
//
// stdout carries the result and nothing else; a failure that ends the call
// leaves as exactly one line of JSON on stderr with a stable kind. In a
// multi-file call each file gets its result on stdout and the exit code is
// that of the first file that failed.
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/engine"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/i18n"
	"github.com/wir-drei-digital/files/internal/syncdir"
)

// Version is set with -ldflags.
var Version = "dev"

// SchemaVersion of every --json document.
const SchemaVersion = 1

// Opener builds the adapter for an account.
type Opener func(a *app, name string, acct *config.Account, st *copies.Store) (adapter.Adapter, error)

type app struct {
	res            *config.Resolved
	getenv         func(string) string
	stdout, stderr io.Writer
	lang           string

	// Test seams.
	stdin      io.Reader
	isTerminal func() bool
	hostname   func() (string, error)
	open       Opener
	freeBytes  func(string) (int64, error)
	now        func() time.Time

	// started is set once a command's own code runs.
	started bool
}

// Execute is the process entry point; it returns the exit code.
func Execute(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); stop() }()
	a := &app{getenv: os.Getenv, stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin,
		isTerminal: stdinIsTerminal, hostname: os.Hostname}
	return a.run(ctx, args)
}

func (a *app) t(key string, args ...any) string { return i18n.T(a.lang, key, args...) }

func (a *app) run(ctx context.Context, args []string) int {
	a.lang = i18n.Normalize(a.getenv("FILES_LANG"))
	if a.getenv("FILES_LANG") == "" {
		a.lang = i18n.Normalize(a.getenv("LANG"))
	}
	if a.open == nil {
		a.open = openBackend
	}
	if a.stdin == nil {
		a.stdin = strings.NewReader("")
	}
	if a.isTerminal == nil {
		a.isTerminal = func() bool { return false }
	}
	if a.hostname == nil {
		a.hostname = func() (string, error) { return "test", nil }
	}
	res, err := config.Resolve(a.getenv, proxyOnlyBuild)
	if err != nil {
		return a.renderError(a.configErr(err))
	}
	a.res = res
	a.lang = i18n.Normalize(res.Lang)
	root := a.newRoot()
	root.SetArgs(args)
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	if err := root.ExecuteContext(ctx); err != nil {
		return a.renderError(err)
	}
	return 0
}

func (a *app) configErr(err error) *errs.Error {
	if ce, ok := err.(*config.Err); ok {
		return errs.New(errs.Usage, "").Msg("%s", a.t(ce.Key, ce.Args...))
	}
	return errs.New(errs.Usage, "").Msg("%s", err.Error())
}

// exitCode ends a call whose results are on stdout without a stderr line.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit %d", int(e)) }

func (a *app) renderError(err error) int {
	if c, ok := err.(exitCode); ok {
		return int(c)
	}
	e := errs.As(err)
	if e == nil {
		e = errs.New(errs.Usage, "").Msg("%s", err.Error())
		if a.started {
			// Something may have been sent: never claim "nothing was sent".
			e = errs.New(errs.Server, "unexpected").Msg("%s", err.Error())
		}
		if err == context.Canceled {
			e = errs.New(errs.Transport, "network").Msg("interrupted")
		}
	}
	if e.Message == "" {
		e.Message = a.t(i18n.ErrorKey(e.Kind, e.Reason()))
	}
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	raw, _ := marshal(e)
	fmt.Fprintln(a.stderr, string(raw))
	return e.ExitCode()
}

// printJSON writes v with schema_version first. v must marshal to an object.
func (a *app) printJSON(v any) error {
	raw, err := marshal(v)
	if err != nil {
		return err
	}
	out := []byte(fmt.Sprintf(`{"schema_version":%d`, SchemaVersion))
	if len(raw) > 2 {
		out = append(out, ',')
		out = append(out, raw[1:len(raw)-1]...)
	}
	out = append(out, '}', '\n')
	_, err = a.stdout.Write(out)
	return err
}

func (a *app) println(format string, args ...any) { fmt.Fprintf(a.stdout, format+"\n", args...) }

func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// account opens the chosen account, ready to work. write marks commands
// that write locally or remotely: they check the sync folder.
func (a *app) account(flag string, write bool) (*engine.Account, error) {
	return a.openAccount(flag, write, false)
}

// localAccount also opens an account that is not connected, for commands
// that only look at the copies; its Adapter is nil then.
func (a *app) localAccount(flag string, write bool) (*engine.Account, error) {
	return a.openAccount(flag, write, true)
}

func (a *app) openAccount(flag string, write, local bool) (*engine.Account, error) {
	name, acct, err := a.res.Pick(flag, a.getenv("FILES_ACCOUNT"))
	if err != nil {
		return nil, a.configErr(err)
	}
	connected := a.res.Connected(acct)
	if !connected && !local {
		// Never another account instead: the person connects this one.
		return nil, errs.New(errs.Auth, "not_connected").With("account", name)
	}
	root := a.res.CopiesRoot(name, acct)
	if write && a.res.Mode == config.ModeLocal {
		if s := syncdir.Find(root, a.res.Home); s != "" {
			return nil, errs.New(errs.Refused, "sync_folder").With("sync_folder", s)
		}
	}
	st, err := copies.Open(root, name)
	if err != nil {
		return nil, errs.New(errs.NoLocalRoom, "").Msg("%s: %v", a.t("kind.no_local_room"), err)
	}
	st.Identity = acct.Identity()
	var ad adapter.Adapter
	if connected {
		if ad, err = a.open(a, name, acct, st); err != nil {
			return nil, err
		}
	}
	pol := engine.Policy{
		ReadOnly:       acct.Policy.ReadOnly || a.res.ReadOnly,
		AllowMove:      acct.Policy.MoveAllowed(),
		MaxCopiesBytes: acct.Policy.MaxCopiesBytes,
	}
	return &engine.Account{
		Name: name, Backend: acct.Backend, Adapter: ad, Store: st, Policy: pol,
		Lang: a.lang, FreeBytes: a.freeBytes, Now: a.now, Proxy: a.res.Mode == config.ModeProxy, Unconnected: !connected,
	}, nil
}

// stdinIsTerminal reports whether stdin is a terminal (a character device).
func stdinIsTerminal() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
