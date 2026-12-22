// Package nextcloud runs the real binaries against the Nextcloud of
// compose.yaml (seeded by setup.sh): the proxyonly build through the test
// proxy, as in a platform's sandbox. FILES_LIVE=1 turns it on.
package nextcloud

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wir-drei-digital/files/e2e/proxy"
)

func base() string {
	if u := os.Getenv("FILES_E2E_URL"); u != "" {
		return u
	}
	return "http://127.0.0.1:8090"
}

func secret(t *testing.T, user string) string {
	t.Helper()
	if os.Getenv("FILES_LIVE") != "1" {
		t.Skip("FILES_LIVE=1 runs against the e2e Nextcloud")
	}
	b, err := os.ReadFile(filepath.Join(".state", user+".apppassword"))
	if err != nil {
		t.Fatalf("run e2e/nextcloud/setup.sh first: %v", err)
	}
	return strings.TrimSpace(string(b))
}

func build(t *testing.T, tags string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "files")
	args := []string{"build", "-o", bin}
	if tags != "" {
		args = append(args, "-tags", tags)
	}
	cmd := exec.Command("go", append(args, "../../cmd/files")...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return bin
}

// countUpstream counts what reaches Nextcloud.
type countUpstream struct {
	n atomic.Int32
}

func (c *countUpstream) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

type sandbox struct {
	t      *testing.T
	bin    string
	dir    string
	root   string // the test's own folder in the team folder Brand
	copies string
	up     *countUpstream
}

func newSandbox(t *testing.T, appPassword string) *sandbox {
	return newSandboxFor(t, "daniel", appPassword)
}

func newSandboxFor(t *testing.T, login, appPassword string) *sandbox {
	t.Helper()
	if os.Getenv("FILES_LIVE") != "1" {
		t.Skip("FILES_LIVE=1 runs against the e2e Nextcloud")
	}
	up, _ := url.Parse(base())
	s := &sandbox{t: t, bin: build(t, "proxyonly"), dir: t.TempDir(), up: &countUpstream{}}
	px := httptest.NewServer(proxy.New(proxy.Config{Upstream: up, Login: login, Secret: appPassword, Transport: s.up}))
	t.Cleanup(px.Close)
	s.copies = filepath.Join(s.dir, "copies")
	cfg := map[string]any{"default_account": "nc", "accounts": map[string]any{"nc": map[string]any{
		"backend": "nextcloud", "server": px.URL, "login": login, "copies": s.copies}}}
	b, _ := json.Marshal(cfg)
	os.WriteFile(filepath.Join(s.dir, "accounts.json"), b, 0o600)
	r := make([]byte, 4)
	rand.Read(r)
	s.root = "Brand/e2e-" + hex.EncodeToString(r)
	return s
}

type result struct {
	code           int
	stdout, stderr string
}

func (s *sandbox) files(args ...string) result {
	s.t.Helper()
	cmd := exec.Command(s.bin, args...)
	cmd.Env = append(os.Environ(), "HOME="+s.dir, "FILES_MODE=proxy", "FILES_ALLOW_CUSTOM_BASE=1",
		"FILES_CONFIG="+filepath.Join(s.dir, "accounts.json"), "FILES_LANG=en")
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		s.t.Fatal(err)
	}
	return result{code, so.String(), se.String()}
}

func (s *sandbox) local(p string) string { return filepath.Join(s.copies, filepath.FromSlash(p)) }

// michael is the person working in the same team folder.
func michael(t *testing.T, method, p string, body string) (int, string) {
	t.Helper()
	var rd io.Reader
	if body != "" || method == "PUT" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, base()+"/remote.php/dav/files/michael/"+(&url.URL{Path: p}).EscapedPath(), rd)
	req.SetBasicAuth("michael", secret(t, "michael"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func want(t *testing.T, r result, code int, contains string) {
	t.Helper()
	if r.code != code || !strings.Contains(r.stdout+r.stderr, contains) {
		t.Fatalf("want exit %d with %q, got %+v", code, contains, r)
	}
}

// A person changes the file while the agent works on it: the push ends
// with changed, the person's version stays, a side pull and a merged push
// go through (Review Focus 1).
func TestPersonChangesTheFileMeanwhile(t *testing.T) {
	s := newSandbox(t, secret(t, "daniel"))
	michael(t, "MKCOL", s.root, "")
	t.Cleanup(func() { michael(t, "DELETE", s.root, "") })
	f := s.root + "/Angebot.txt"
	michael(t, "PUT", f, "v1\n")
	want(t, s.files("pull", f), 0, "ok")
	os.WriteFile(s.local(f), []byte("v1\nagent\n"), 0o644)
	michael(t, "PUT", f, "v1\nperson\n")
	want(t, s.files("push", f), 1, "changed")
	if _, got := michael(t, "GET", f, ""); got != "v1\nperson\n" {
		t.Fatalf("the person's version was overwritten: %q", got)
	}
	want(t, s.files("pull", "--side", f), 0, "side:")
	side := s.local(s.root + "/Angebot (remote).txt")
	if b, _ := os.ReadFile(side); string(b) != "v1\nperson\n" {
		t.Fatalf("side copy %q", b)
	}
	os.WriteFile(s.local(f), []byte("v1\nperson\nagent\n"), 0o644)
	os.Remove(side)
	want(t, s.files("push", f), 0, "ok")
	if _, got := michael(t, "GET", f, ""); got != "v1\nperson\nagent\n" {
		t.Fatalf("merged push: %q", got)
	}
}

// mv never overwrites, mkdir never lands on an existing folder, team folders
// never move, a read-only team folder refuses (Review Focus 12, 15).
func TestOrganizeNeverOverwrites(t *testing.T) {
	s := newSandbox(t, secret(t, "daniel"))
	michael(t, "MKCOL", s.root, "")
	t.Cleanup(func() { michael(t, "DELETE", s.root, "") })
	michael(t, "PUT", s.root+"/A.txt", "a")
	michael(t, "PUT", s.root+"/B.txt", "b")
	want(t, s.files("mv", s.root+"/A.txt", s.root+"/B.txt"), 1, "exists")
	if _, got := michael(t, "GET", s.root+"/B.txt", ""); got != "b" {
		t.Fatalf("B overwritten: %q", got)
	}
	want(t, s.files("mv", s.root+"/A.txt", s.root+"/C.txt"), 0, "moved")
	want(t, s.files("mkdir", s.root), 1, "exists")
	want(t, s.files("mv", "Brand", "Brand2"), 2, "root")
	want(t, s.files("pull", "Vorlagen/Briefvorlage.txt"), 0, "ok")
	os.WriteFile(s.local("Vorlagen/Briefvorlage.txt"), []byte("changed"), 0o644)
	want(t, s.files("push", "Vorlagen/Briefvorlage.txt"), 1, "forbidden")
}

// A login the address has to escape (space, apostrophe) and names full of
// reserved characters do everything: list, new folder, new document, change,
// move, an upload in several chunks.
func TestLoginAndNamesThatNeedEscaping(t *testing.T) {
	const login = "Anna O'Muster"
	s := newSandboxFor(t, login, secret(t, login))
	t.Cleanup(func() { michael(t, "DELETE", s.root, "") })
	want(t, s.files("ls", "Brand"), 0, "")
	want(t, s.files("mkdir", s.root), 0, "")
	f := s.root + "/Ä Bericht, 50% #1 (Anna's).txt"
	os.MkdirAll(filepath.Dir(s.local(f)), 0o755)
	os.WriteFile(s.local(f), []byte("v1\n"), 0o644)
	want(t, s.files("push", f), 0, "ok")
	os.WriteFile(s.local(f), []byte("v2\n"), 0o644)
	want(t, s.files("push", f), 0, "ok")
	if code, got := michael(t, "GET", f, ""); got != "v2\n" {
		t.Fatalf("after the push: %d %q", code, got)
	}
	g := s.root + "/Büro & Co = 100%.txt"
	want(t, s.files("mv", f, g), 0, "moved")
	want(t, s.files("info", g), 0, "")
	big := s.root + "/gross, 1.bin"
	body := bytes.Repeat([]byte("0123456789abcdef"), 12<<20/16)
	os.WriteFile(s.local(big), body, 0o644)
	want(t, s.files("push", big), 0, "ok")
	if _, got := michael(t, "GET", big, ""); got != string(body) {
		t.Fatalf("large file came back with %d bytes", len(got))
	}
}

// Nextcloud's own Apache compresses longer text for whoever accepts it and
// answers with another ETag ("<tag>-gzip"). Such documents are pulled and
// written back like any other.
func TestLongTextDocuments(t *testing.T) {
	s := newSandbox(t, secret(t, "daniel"))
	michael(t, "MKCOL", s.root, "")
	t.Cleanup(func() { michael(t, "DELETE", s.root, "") })
	body := strings.Repeat("Zeile mit Text, die sich gut packen lässt.\n", 900)
	for _, name := range []string{"lang.txt", "lang.html", "lang.json", "lang.xml", "lang.md", "lang.csv", "lang.svg"} {
		f := s.root + "/" + name
		michael(t, "PUT", f, body)
		want(t, s.files("pull", f), 0, "ok")
		if b, _ := os.ReadFile(s.local(f)); string(b) != body {
			t.Fatalf("%s: copy has %d bytes, want %d", name, len(b), len(body))
		}
		os.WriteFile(s.local(f), []byte(body+"agent\n"), 0o644)
		want(t, s.files("push", f), 0, "ok")
		if _, got := michael(t, "GET", f, ""); got != body+"agent\n" {
			t.Fatalf("%s: after the push %d bytes", name, len(got))
		}
	}
}

// A revoked app password: after the first 401 ten more calls send nothing
// (Review Focus 8).
func TestRevokedPasswordStopsAtTheFirst401(t *testing.T) {
	s := newSandbox(t, "revoked-or-wrong-app-password")
	want(t, s.files("ls"), 1, "stopped")
	first := s.up.n.Load()
	for range 10 {
		want(t, s.files("ls"), 1, "stopped")
	}
	if n := s.up.n.Load(); n != first || first != 1 {
		t.Fatalf("%d requests reached Nextcloud, want 1", n)
	}
}

func TestSearchAndList(t *testing.T) {
	s := newSandbox(t, secret(t, "daniel"))
	want(t, s.files("search", "Notiz"), 0, "Projekte Michael/Notizen.txt")
	want(t, s.files("ls", "Vorlagen"), 0, "Briefvorlage.txt")
	r := s.files("info", "Vorlagen/Briefvorlage.txt", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"web_url"`) {
		t.Fatalf("%+v", r)
	}
}
