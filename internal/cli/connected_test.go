package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wir-drei-digital/files/internal/adapter/fake"
)

type acct = map[string]any

// proxyEnv writes an accounts file as a platform would; the adapters are
// fakes whose calls tell whether a request went out.
func proxyEnv(t *testing.T, def string, accounts map[string]acct) *env {
	e := anyEnv(t)
	e.vars["FILES_MODE"] = "proxy"
	e.write(def, accounts)
	for name := range accounts {
		f := fake.New()
		f.TeamFolder("Brand")
		f.Put("Brand/a.txt", "v1")
		e.fakes[name] = f
	}
	return e
}

func (e *env) write(def string, accounts map[string]acct) {
	for name, a := range accounts {
		a["backend"], a["server"] = "nextcloud", "https://cloud.example.ch"
		a["copies"] = filepath.Join(e.home, "copies", name)
	}
	b, _ := json.Marshal(map[string]any{"default_account": def, "accounts": accounts})
	p := filepath.Join(e.home, "accounts.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.vars["FILES_CONFIG"] = p
}

func (o out) wantKind(t *testing.T, kind, reason string) map[string]any {
	t.Helper()
	m := o.errJSON(t)
	d, _ := m["details"].(map[string]any)
	if o.code == 0 || m["kind"] != kind || d["reason"] != reason {
		t.Fatalf("want %s/%s: %+v", kind, reason, o)
	}
	return d
}

func TestProxyUnconnectedAccountSendsNothing(t *testing.T) {
	e := proxyEnv(t, "nc", map[string]acct{"nc": {"connected": false}})
	e.fakes["nc"] = nil // any use of the adapter would panic
	for _, args := range [][]string{
		{"ls"}, {"info", "Brand/a.txt"}, {"search", "a"}, {"pull", "Brand"}, {"push", "Brand"},
		{"mkdir", "Brand/x"}, {"mv", "Brand/a.txt", "Brand/b.txt"},
	} {
		if d := e.run(args...).wantKind(t, "auth", "not_connected"); d["account"] != "nc" {
			t.Fatalf("%v: %+v", args, d)
		}
	}
}

func TestProxyUnconnectedDefaultNeverFallsBack(t *testing.T) {
	e := proxyEnv(t, "nc", map[string]acct{"nc": {"connected": false}, "other": {"connected": true, "login": "anna"}})
	if d := e.run("ls").wantKind(t, "auth", "not_connected"); d["account"] != "nc" {
		t.Fatalf("%+v", d)
	}
	if o := e.run("ls", "--account", "other"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
}

func TestAccountsAndAuthStatusShowConnected(t *testing.T) {
	e := proxyEnv(t, "nc", map[string]acct{"nc": {"connected": false}, "old": {"login": "anna"}})
	rows := e.run("accounts", "--json").json(t)["accounts"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["connected"] != false || rows[1].(map[string]any)["connected"] != true {
		t.Fatalf("%+v", rows)
	}
	rows = e.run("auth", "status", "--json").json(t)["accounts"].([]any)
	if rows[0].(map[string]any)["connection"] != "not_connected" || rows[1].(map[string]any)["connection"] != "connected" {
		t.Fatalf("%+v", rows)
	}
}

func TestLocalModeIgnoresConnected(t *testing.T) {
	e := newEnv(t)
	e.account("firma")
	p := filepath.Join(e.home, "cfg", "config.json")
	if err := os.WriteFile(p, []byte(`{"accounts":{"firma":{"backend":"fake","connected":false}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if o := e.run("ls"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
}

func (e *env) edit(name, text string) {
	if err := os.WriteFile(filepath.Join(e.home, "copies", "nc", "Brand", name), []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func count(t *testing.T, o out, key string) float64 {
	t.Helper()
	return o.json(t)["accounts"].([]any)[0].(map[string]any)[key].(float64)
}

func TestReconnectWithOtherLoginMakesCopiesForeign(t *testing.T) {
	e := proxyEnv(t, "nc", map[string]acct{"nc": {"login": "anna", "connection_id": "c1"}})
	e.fakes["nc"].Put("Brand/b.txt", "v1")
	if o := e.run("pull", "Brand"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	e.edit("a.txt", "anna's edit")

	e.write("nc", map[string]acct{"nc": {"login": "bert", "connection_id": "c2"}})
	o := e.run("push", "Brand/a.txt", "--json")
	r := o.json(t)["results"].([]any)[0].(map[string]any)
	if o.code == 0 || r["kind"] != "refused" || r["reason"] != "other_account" {
		t.Fatalf("%+v", o)
	}
	if got, _ := e.fakes["nc"].Content("Brand/a.txt"); got != "v1" {
		t.Fatalf("anna's edit was written as bert: %q", got)
	}
	if n := count(t, e.run("status", "--local", "--json"), "other_account"); n != 2 {
		t.Fatalf("other_account %v", n)
	}
	// The unchanged one can go and come back, the edited one stays.
	if o := e.run("drop", "Brand/b.txt"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	if o := e.run("pull", "Brand/b.txt"); o.code != 0 {
		t.Fatalf("%+v", o)
	}
	if o := e.run("drop", "Brand/a.txt"); o.code == 0 {
		t.Fatalf("unwritten work was dropped: %+v", o)
	}
}

func TestReconnectWithSameLoginKeepsCopies(t *testing.T) {
	e := proxyEnv(t, "nc", map[string]acct{"nc": {"login": "Anna", "connection_id": "c1"}})
	e.run("pull", "Brand")
	e.edit("a.txt", "v2")
	e.write("nc", map[string]acct{"nc": {"login": "anna", "connection_id": "c2"}})
	o := e.run("push", "Brand")
	if got, _ := e.fakes["nc"].Content("Brand/a.txt"); o.code != 0 || got != "v2" {
		t.Fatalf("%q %+v", got, o)
	}
}

func TestUnconnectedAccountKeepsItsCounts(t *testing.T) {
	e := proxyEnv(t, "nc", map[string]acct{"nc": {"login": "anna"}})
	e.run("pull", "Brand")
	e.edit("a.txt", "v2")
	e.write("nc", map[string]acct{"nc": {"connected": false}})
	for _, args := range [][]string{{"status", "--local", "--json"}, {"status", "--json"}} {
		o := e.run(args...)
		row := o.json(t)["accounts"].([]any)[0].(map[string]any)
		if o.code != 0 || row["connection"] != "not_connected" || row["modified"] != float64(1) {
			t.Fatalf("%v: %+v", args, o)
		}
	}
}
