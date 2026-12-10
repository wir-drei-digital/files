//go:build !proxyonly

package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/conn"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/store"
)

// nextcloudFlow is a minimal Login Flow v2 that approves at the first poll.
type nextcloudFlow struct {
	srv     *httptest.Server
	login   string
	revoked atomic.Int32
	ua      string
}

func newFlow(t *testing.T, login string) *nextcloudFlow {
	f := &nextcloudFlow{login: login}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.php/login/v2":
			f.ua = r.Header.Get("User-Agent")
			json.NewEncoder(w).Encode(map[string]any{
				"poll":  map[string]string{"token": "t", "endpoint": f.srv.URL + "/index.php/login/v2/poll"},
				"login": f.srv.URL + "/login/flow",
			})
		case "/index.php/login/v2/poll":
			json.NewEncoder(w).Encode(map[string]string{"server": f.srv.URL, "loginName": f.login, "appPassword": "pw"})
		case "/ocs/v2.php/core/apppassword":
			f.revoked.Add(1)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func signInEnv(t *testing.T) (*env, *store.MemKeychain) {
	e := newEnv(t)
	e.vars["FILES_ALLOW_CUSTOM_BASE"] = "1"
	kc := &store.MemKeychain{}
	oldKC, oldPoll, oldOpen := keychainFor, loginPoll, openBrowser
	keychainFor = func() store.Keychain { return kc }
	loginPoll = time.Millisecond
	openBrowser = func(string) error { return nil }
	t.Cleanup(func() { keychainFor, loginPoll, openBrowser = oldKC, oldPoll, oldOpen })
	return e, kc
}

func (e *env) nextcloud(name, server, login string) {
	e.run("config", "set", "account."+name+".backend", "nextcloud")
	e.run("config", "set", "account."+name+".server", server)
	if login != "" {
		e.run("config", "set", "account."+name+".login", login)
	}
}

func authRows(t *testing.T, o out) map[string]map[string]any {
	rows := map[string]map[string]any{}
	for _, r := range o.json(t)["accounts"].([]any) {
		m := r.(map[string]any)
		rows[m["account"].(string)] = m
	}
	return rows
}

func TestNextcloudLoginStatusLogout(t *testing.T) {
	e, kc := signInEnv(t)
	f := newFlow(t, "agent")
	e.nextcloud("firma", f.srv.URL, "")
	if r := authRows(t, e.run("auth", "status", "--json"))["firma"]; r["connection"] != "not_connected" {
		t.Fatalf("before login: %v", r)
	}
	o := e.run("auth", "login", "--no-browser", "--json")
	if o.code != 0 {
		t.Fatalf("%+v", o)
	}
	if !strings.Contains(o.stderr, "/login/flow") || f.ua != "files CLI on testhost" {
		t.Fatalf("stderr %q ua %q", o.stderr, f.ua)
	}
	if kc.Len() != 1 {
		t.Fatal("no key in the keychain")
	}
	r := authRows(t, e.run("auth", "status", "--json"))["firma"]
	if r["connection"] != "connected" || r["storage"] != "keychain" {
		t.Fatalf("after login: %v", r)
	}
	// The login that signed in is recorded in the account.
	cfg, _ := config.Load(filepath.Join(e.home, "cfg", "config.json"))
	if cfg.Accounts["firma"].Login != "agent" {
		t.Fatalf("login not recorded: %+v", cfg.Accounts["firma"])
	}
	o = e.run("auth", "logout")
	if o.code != 0 || f.revoked.Load() != 1 {
		t.Fatalf("%+v revoked %d", o, f.revoked.Load())
	}
	if r := authRows(t, e.run("auth", "status", "--json"))["firma"]; r["connection"] != "not_connected" {
		t.Fatalf("after logout: %v", r)
	}
	if kc.Len() != 0 {
		t.Fatal("key left in the keychain")
	}
}

func TestLoginWithOtherLoginStoresNothing(t *testing.T) {
	e, kc := signInEnv(t)
	f := newFlow(t, "intruder")
	e.nextcloud("firma", f.srv.URL, "agent")
	o := e.run("auth", "login", "--no-browser")
	if o.code != 2 {
		t.Fatalf("%+v", o)
	}
	lines := strings.Split(strings.TrimSpace(o.stderr), "\n")
	var m map[string]any
	json.Unmarshal([]byte(lines[len(lines)-1]), &m)
	d := m["details"].(map[string]any)
	if d["reason"] != "other_account" || d["configured"] != "agent" || d["signed_in"] != "intruder" {
		t.Fatalf("%v", m)
	}
	if kc.Len() != 0 || f.revoked.Load() != 1 {
		t.Fatalf("stored %d revoked %d", kc.Len(), f.revoked.Load())
	}
}

func TestLoginLiftsStop(t *testing.T) {
	e, _ := signInEnv(t)
	f := newFlow(t, "agent")
	e.nextcloud("firma", f.srv.URL, "")
	cs, err := copies.Open(filepath.Join(e.home, "Files", "firma"), "firma")
	if err != nil {
		t.Fatal(err)
	}
	conn.Save(cs, conn.State{State: conn.Stopped})
	if o := e.run("auth", "login", "--no-browser"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	if st := conn.Load(cs, time.Now()); st.State != conn.Connected {
		t.Fatalf("stop not lifted: %s", st.State)
	}
}

func TestLogoutAfterStopDoesNotSendThePassword(t *testing.T) {
	e, _ := signInEnv(t)
	f := newFlow(t, "agent")
	e.nextcloud("firma", f.srv.URL, "")
	e.run("auth", "login", "--no-browser")
	cs, _ := copies.Open(filepath.Join(e.home, "Files", "firma"), "firma")
	conn.Save(cs, conn.State{State: conn.Stopped})
	o := e.run("auth", "logout")
	if o.code != 0 || f.revoked.Load() != 0 || !strings.Contains(o.stdout, "Settings > Security") {
		t.Fatalf("%+v revoked %d", o, f.revoked.Load())
	}
}

func TestKDriveTokenFromStdin(t *testing.T) {
	e, _ := signInEnv(t)
	e.run("config", "set", "account.drive.backend", "kdrive")
	if o := e.run("auth", "login"); o.code != 2 {
		t.Fatalf("without --token-stdin: %+v", o)
	}
	e.stdin = "tok-123\n"
	if o := e.run("auth", "login", "--token-stdin"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	a := &app{getenv: func(k string) string { return e.vars[k] }}
	res, err := config.Resolve(a.getenv, false)
	if err != nil {
		t.Fatal(err)
	}
	a.res = res
	s, err := a.signer("drive", res.File.Accounts["drive"])
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", "https://api.infomaniak.com/x", nil)
	s.Sign(req)
	if req.Header.Get("Authorization") != "Bearer tok-123" {
		t.Fatal("token not used")
	}
	e.stdin = ""
	if o := e.run("auth", "logout"); o.code != 0 || !strings.Contains(o.stdout, "API tokens") {
		t.Fatalf("%+v", o)
	}
}

func TestSignerWithoutCredentialIsNotConnected(t *testing.T) {
	e, _ := signInEnv(t)
	e.nextcloud("firma", "https://cloud.example.ch", "")
	a := &app{getenv: func(k string) string { return e.vars[k] }}
	a.res, _ = config.Resolve(a.getenv, false)
	_, err := a.signer("firma", a.res.File.Accounts["firma"])
	if err == nil || !strings.Contains(err.Error(), "not_connected") {
		t.Fatalf("got %v", err)
	}
}

func TestInit(t *testing.T) {
	e, _ := signInEnv(t)
	if o := e.run("init"); o.code != 2 {
		t.Fatalf("without a terminal: %+v", o)
	}
	f := newFlow(t, "agent")
	e.tty = true
	e.stdin = "firma\nnextcloud\n" + f.srv.URL + "\n\n\ny\n"
	o := e.run("init")
	if o.code != 0 {
		t.Fatalf("%+v", o)
	}
	cfg, _ := config.Load(filepath.Join(e.home, "cfg", "config.json"))
	a := cfg.Accounts["firma"]
	if a == nil || a.Server != f.srv.URL || a.Login != "agent" || cfg.DefaultAccount != "firma" {
		t.Fatalf("%+v %+v", cfg, a)
	}
	if _, err := os.Stat(filepath.Join(e.home, "cfg", "credentials", "firma.enc")); err != nil {
		t.Fatal("no credential after init")
	}
}

func TestSignInRefusedInProxyMode(t *testing.T) {
	e, _ := signInEnv(t)
	cfg := filepath.Join(e.home, "accounts.json")
	os.WriteFile(cfg, []byte(`{"accounts":{"nc":{"backend":"nextcloud","server":"https://cloud.example.ch","copies":"`+filepath.ToSlash(filepath.Join(e.home, "nc"))+`"}}}`), 0o600)
	e.vars["FILES_MODE"] = "proxy"
	e.vars["FILES_CONFIG"] = cfg
	for _, args := range [][]string{{"auth", "login"}, {"auth", "logout"}, {"init"}} {
		o := e.run(args...)
		if o.code != 2 || !strings.Contains(o.stderr, `"proxy_mode"`) {
			t.Fatalf("%v: %+v", args, o)
		}
	}
}

func TestSignerRefusesACredentialOfAnotherServer(t *testing.T) {
	e, _ := signInEnv(t)
	f := newFlow(t, "agent")
	e.nextcloud("firma", f.srv.URL, "")
	if o := e.run("auth", "login", "--no-browser"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	signer := func() error {
		a := &app{getenv: func(k string) string { return e.vars[k] }}
		a.res, _ = config.Resolve(a.getenv, false)
		_, err := a.signer("firma", a.res.File.Accounts["firma"])
		return err
	}
	if err := signer(); err != nil {
		t.Fatalf("own server: %v", err)
	}
	// An agent points the account elsewhere: the password must not follow.
	e.run("config", "set", "account.firma.server", "https://other.example")
	if err := signer(); !errs.Is(err, errs.Auth, "reconnect_required") {
		t.Fatalf("other server: %v", err)
	}
	e.run("config", "set", "account.firma.server", f.srv.URL)
	e.run("config", "set", "account.firma.login", "someone")
	if err := signer(); err == nil {
		t.Fatal("other login accepted")
	}
}

func TestLoginKeepsALockout(t *testing.T) {
	e, _ := signInEnv(t)
	f := newFlow(t, "agent")
	e.nextcloud("firma", f.srv.URL, "")
	cs, _ := copies.Open(filepath.Join(e.home, "Files", "firma"), "firma")
	conn.Save(cs, conn.State{State: conn.Lockout, Until: time.Now().Add(30 * time.Minute)})
	if o := e.run("auth", "login", "--no-browser"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	if st := conn.Load(cs, time.Now()); st.State != conn.Lockout {
		t.Fatalf("login cleared the lockout: %s", st.State)
	}
	// Logout during the lockout sends nothing either.
	if o := e.run("auth", "logout"); o.code != 0 || f.revoked.Load() != 0 {
		t.Fatalf("%+v revoked %d", o, f.revoked.Load())
	}
}

func TestLogoutWithoutServerStillSignsOut(t *testing.T) {
	e, kc := signInEnv(t)
	f := newFlow(t, "agent")
	e.nextcloud("firma", f.srv.URL, "")
	e.run("auth", "login", "--no-browser")
	f.srv.Close()
	o := e.run("auth", "logout")
	if o.code != 0 || kc.Len() != 0 || !strings.Contains(o.stdout, "could not be reached") {
		t.Fatalf("%+v keys %d", o, kc.Len())
	}
}
