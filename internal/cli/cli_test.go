package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/adapter/fake"
	"github.com/wir-drei-digital/files/internal/config"
	"github.com/wir-drei-digital/files/internal/copies"
)

type env struct {
	t     *testing.T
	home  string
	vars  map[string]string
	fakes map[string]*fake.Fake
	stdin string
	tty   bool
}

// newEnv is a local-mode environment; the proxyonly build skips it.
func newEnv(t *testing.T) *env {
	if proxyOnlyBuild {
		t.Skip("local mode is not in the proxyonly build")
	}
	return anyEnv(t)
}

func anyEnv(t *testing.T) *env {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	e := &env{t: t, home: home, fakes: map[string]*fake.Fake{}, vars: map[string]string{
		"HOME": home, "FILES_CONFIG_DIR": filepath.Join(home, "cfg"), "LANG": "en_US.UTF-8",
	}}
	return e
}

func (e *env) account(name string) *fake.Fake {
	f := fake.New()
	f.TeamFolder("Brand")
	e.fakes[name] = f
	e.run("config", "set", "account."+name+".backend", "fake")
	return f
}

type out struct {
	code           int
	stdout, stderr string
}

func (e *env) run(args ...string) out {
	var so, se bytes.Buffer
	a := &app{
		getenv: func(k string) string { return e.vars[k] },
		stdout: &so, stderr: &se,
		open: func(_ *app, name string, _ *config.Account, _ *copies.Store) (adapter.Adapter, error) {
			return e.fakes[name], nil
		},
		freeBytes:  func(string) (int64, error) { return 100 << 30, nil },
		stdin:      strings.NewReader(e.stdin),
		isTerminal: func() bool { return e.tty },
		hostname:   func() (string, error) { return "testhost", nil },
	}
	code := a.run(context.Background(), args)
	return out{code, so.String(), se.String()}
}

func (o out) errJSON(t *testing.T) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(o.stderr), "\n")
	if len(lines) != 1 {
		t.Fatalf("stderr is not one line: %q", o.stderr)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatalf("stderr not JSON: %q", o.stderr)
	}
	return m
}

func (o out) json(t *testing.T) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(o.stdout), &m); err != nil {
		t.Fatalf("stdout not JSON: %q (stderr %q)", o.stdout, o.stderr)
	}
	if m["schema_version"] != float64(1) {
		t.Fatalf("schema_version missing: %q", o.stdout)
	}
	return m
}

func TestPullEditPush(t *testing.T) {
	e := newEnv(t)
	f := e.account("firma")
	f.Put("Brand/Angebot.txt", "v1")
	o := e.run("pull", "Brand", "--json")
	if o.code != 0 {
		t.Fatalf("%+v", o)
	}
	root := o.json(t)["root"].(string)
	if root != filepath.Join(e.home, "Files", "firma") {
		t.Fatalf("root %s", root)
	}
	os.WriteFile(filepath.Join(root, "Brand", "Angebot.txt"), []byte("v2 longer"), 0o644)
	o = e.run("push", "Brand", "--json")
	if o.code != 0 {
		t.Fatalf("%+v", o)
	}
	rs := o.json(t)["results"].([]any)
	if r := rs[0].(map[string]any); r["result"] != "ok" || r["web_url"] == "" {
		t.Fatalf("%v", rs)
	}
	if c, _ := f.Content("Brand/Angebot.txt"); c != "v2 longer" {
		t.Fatal(c)
	}
}

func TestConflictExitCode(t *testing.T) {
	e := newEnv(t)
	f := e.account("firma")
	f.Put("Brand/A.txt", "v1")
	e.run("pull", "Brand/A.txt")
	os.WriteFile(filepath.Join(e.home, "Files", "firma", "Brand", "A.txt"), []byte("agent!"), 0o644)
	f.Put("Brand/A.txt", "human")
	o := e.run("push", "Brand/A.txt", "--json")
	if o.code != 1 || o.stderr != "" {
		t.Fatalf("%+v", o)
	}
	r := o.json(t)["results"].([]any)[0].(map[string]any)
	if r["kind"] != "changed" {
		t.Fatalf("%v", r)
	}
}

func TestErrorIsOneJSONLine(t *testing.T) {
	e := newEnv(t)
	f := e.account("firma")
	f.Put("Brand/A.txt", "a")
	o := e.run("mv", "Brand", "Marke")
	if o.code != 2 {
		t.Fatalf("%+v", o)
	}
	m := o.errJSON(t)
	if m["kind"] != "refused" || m["details"].(map[string]any)["reason"] != "root" || m["error"] == "" {
		t.Fatalf("%v", m)
	}
	o = e.run("pull")
	if o.code != 2 || o.errJSON(t)["kind"] != "usage" {
		t.Fatalf("%+v", o)
	}
	e.vars["LANG"] = "de_CH.UTF-8"
	o = e.run("info", "Brand/nope.txt")
	if o.code != 1 || !strings.Contains(o.errJSON(t)["error"].(string), "gefunden") {
		t.Fatalf("%+v", o)
	}
}

// Review Focus 7: copies inside a sync client's folder are refused.
func TestSyncFolderRefused(t *testing.T) {
	e := newEnv(t)
	f := e.account("firma")
	f.Put("Brand/A.txt", "a")
	cs := filepath.Join(e.home, "Library", "CloudStorage", "OneDrive-Firma")
	os.MkdirAll(cs, 0o755)
	link := filepath.Join(e.home, "Docs")
	os.Symlink(cs, link)
	e.run("config", "set", "account.firma.copies", "~/Docs/files")
	o := e.run("pull", "Brand")
	if o.code != 2 || o.errJSON(t)["details"].(map[string]any)["reason"] != "sync_folder" {
		t.Fatalf("%+v", o)
	}
}

// Review Focus 24: two accounts, separate status, no overlap.
func TestTwoAccounts(t *testing.T) {
	e := newEnv(t)
	a := e.account("firma")
	b := e.account("kunde")
	a.Put("Brand/A.txt", "a")
	b.Put("Brand/B.txt", "b")
	e.run("pull", "Brand", "--account", "firma")
	e.run("pull", "Brand", "--account", "kunde")
	os.WriteFile(filepath.Join(e.home, "Files", "kunde", "Brand", "B.txt"), []byte("bb"), 0o644)
	o := e.run("status", "--local", "--json")
	accts := o.json(t)["accounts"].([]any)
	if len(accts) != 2 {
		t.Fatalf("%s", o.stdout)
	}
	for _, x := range accts {
		m := x.(map[string]any)
		if _, ok := m["paths"]; ok {
			t.Fatal("paths in --local --json")
		}
		want := map[string]float64{"firma": 0, "kunde": 1}[m["account"].(string)]
		if m["modified"] != want {
			t.Fatalf("%v", m)
		}
	}
	e.run("config", "set", "account.kunde.copies", "~/Files/firma/sub")
	o = e.run("accounts")
	if o.code != 2 || !strings.Contains(o.stderr, "overlap") {
		t.Fatalf("%+v", o)
	}
}

func TestProxyModeConfigIsReadOnly(t *testing.T) {
	e := anyEnv(t)
	cfg := filepath.Join(e.home, "proxy.json")
	copiesDir, _ := json.Marshal(filepath.Join(e.home, "files", "nextcloud"))
	os.WriteFile(cfg, []byte(`{"accounts":{"nextcloud":{"backend":"fake","copies":`+string(copiesDir)+`}}}`), 0o644)
	e.vars["FILES_MODE"] = "proxy"
	e.vars["FILES_CONFIG"] = cfg
	e.fakes["nextcloud"] = fake.New()
	o := e.run("config", "set", "lang", "de")
	if o.code != 2 {
		t.Fatalf("%+v", o)
	}
	o = e.run("auth", "status", "--json")
	if o.code != 0 || o.json(t)["mode"] != "proxy" {
		t.Fatalf("%+v", o)
	}
	delete(e.vars, "FILES_CONFIG")
	if o = e.run("status"); o.code != 2 {
		t.Fatalf("proxy without FILES_CONFIG: %+v", o)
	}
	// The proxyonly build stays in proxy mode whatever FILES_MODE says.
	e.vars["FILES_MODE"] = "local"
	if o = e.run("status"); proxyOnlyBuild && o.code != 2 {
		t.Fatalf("proxyonly build left proxy mode: %+v", o)
	}
}

func TestRegistryMatchesCommands(t *testing.T) {
	a := &app{res: &config.Resolved{File: &config.File{}}}
	have := map[string]bool{}
	var walk func(c *cobra.Command, prefix string)
	walk = func(c *cobra.Command, prefix string) {
		for _, s := range c.Commands() {
			name := strings.TrimSpace(prefix + " " + s.Name())
			if s.HasSubCommands() {
				walk(s, name)
				continue
			}
			have[name] = true
		}
	}
	walk(a.newRoot(), "")
	inReg := map[string]bool{}
	for _, s := range registry {
		inReg[s.Command] = true
		if !have[s.Command] {
			t.Errorf("registry has %q, the CLI does not", s.Command)
		}
	}
	for c := range have {
		if !inReg[c] && c != "help" {
			t.Errorf("command %q missing from the registry", c)
		}
	}
}
