package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/conn"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/guard"
	"github.com/wir-drei-digital/files/internal/httpx"
)

const dav = `/remote\.php/dav/files/[^/]+/.*`

var routes = []guard.Route{
	guard.R("GET", dav, guard.Read),
	guard.R("PROPFIND", dav, guard.Read),
	guard.R("MOVE", dav, guard.Move),
	guard.R("GET", `/ocs/v2\.php/core/apppassword`, guard.Read),
}

// upstream records what reached the storage.
type upstream struct {
	srv         *httptest.Server
	hits        atomic.Int32
	auth        atomic.Value
	destination atomic.Value
	status      atomic.Int32
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{}
	u.status.Store(200)
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.hits.Add(1)
		user, pass, _ := r.BasicAuth()
		u.auth.Store(user + ":" + pass)
		u.destination.Store(r.Header.Get("Destination"))
		w.WriteHeader(int(u.status.Load()))
	}))
	t.Cleanup(u.srv.Close)
	return u
}

type rig struct {
	up    *upstream
	px    *httptest.Server
	store *copies.Store
	c     *httpx.Client
	now   time.Time
}

func newRig(t *testing.T, cfg Config) *rig {
	r := &rig{up: newUpstream(t), now: time.Now()}
	cfg.Upstream, _ = url.Parse(r.up.srv.URL)
	if cfg.Login == "" {
		cfg.Login = "agent"
	}
	r.px = httptest.NewServer(New(cfg))
	t.Cleanup(r.px.Close)
	st, err := copies.Open(t.TempDir(), "nc")
	if err != nil {
		t.Fatal(err)
	}
	r.store = st
	r.c, err = httpx.New(httpx.Options{
		Base: r.px.URL, Routes: routes, Proxy: true, AllowCustomBase: true, Store: st,
		Policy: httpx.Policy{StopOn401: true, LockoutOn429: 30 * time.Minute},
		Now:    func() time.Time { return r.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) do(method, path string, h map[string]string) (*http.Response, error) {
	req, _ := http.NewRequest(method, r.c.URL(path), nil)
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := r.c.Do(req)
	if err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	return resp, err
}

func TestProxyAddsTheCredential(t *testing.T) {
	r := newRig(t, Config{Secret: "pw"})
	if _, err := r.do("GET", "remote.php/dav/files/agent/a.txt", nil); err != nil {
		t.Fatal(err)
	}
	if r.up.auth.Load() != "agent:pw" {
		t.Fatalf("upstream saw %v", r.up.auth.Load())
	}
}

func TestProxyRewritesDestination(t *testing.T) {
	r := newRig(t, Config{Secret: "pw"})
	_, err := r.do("MOVE", "remote.php/dav/files/agent/a.txt", map[string]string{
		"Destination": r.px.URL + "/remote.php/dav/files/agent/b.txt", "Overwrite": "F",
	})
	if err != nil {
		t.Fatal(err)
	}
	if d := r.up.destination.Load(); d != r.up.srv.URL+"/remote.php/dav/files/agent/b.txt" {
		t.Fatalf("destination %v", d)
	}
}

func TestProxyRefusals(t *testing.T) {
	r := newRig(t, Config{Secret: "pw"})
	for _, path := range []string{
		"remote.php/dav/files/other/a.txt", // another user's files
		"ocs/v2.php/core/apppassword",      // the credential itself
	} {
		_, err := r.do("GET", path, nil)
		if !errs.Is(err, errs.ProxyRefused) {
			t.Fatalf("%s: %v", path, err)
		}
	}
	_, err := r.do("MOVE", "remote.php/dav/files/agent/a.txt", map[string]string{
		"Destination": r.px.URL + "/remote.php/dav/files/other/a.txt", "Overwrite": "F",
	})
	if !errs.Is(err, errs.ProxyRefused) {
		t.Fatalf("move into another user's files: %v", err)
	}
	// Dot segments and encoded separators that would resolve outside the
	// allowlist on the storage (a client around files' guard).
	for _, tc := range []struct{ method, path, dest string }{
		{"DELETE", "/remote.php/dav/uploads/agent/../../../../ocs/v2.php/core/apppassword", ""},
		{"GET", "/remote.php/dav/files/agent/%2e%2e/other/secret.txt", ""},
		{"POST", "/remote.php/dav/files/agent/../../../../ocs/v2.php/apps/files_sharing/api/v1/shares", ""},
		{"GET", "/remote.php/dav/files/agent/a%2F..%2F..%2Fother/x", ""},
		{"MOVE", "/remote.php/dav/files/agent/a.txt", "/remote.php/dav/files/agent/../other/a.txt"},
	} {
		req, _ := http.NewRequest(tc.method, r.px.URL+tc.path, nil)
		if tc.dest != "" {
			req.Header.Set("Destination", r.px.URL+tc.dest)
			req.Header.Set("Overwrite", "F")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil || resp.StatusCode != 403 || resp.Header.Get("x-proxy-reply") != "refused" {
			t.Fatalf("%s %s: %v %v", tc.method, tc.path, resp, err)
		}
		resp.Body.Close()
	}
	// A client that brings its own credential (around files' guard).
	req, _ := http.NewRequest("GET", r.px.URL+"/remote.php/dav/files/agent/a.txt", nil)
	req.SetBasicAuth("agent", "guess")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 403 || resp.Header.Get("x-proxy-reply") != "refused" {
		t.Fatalf("%v %v", resp, err)
	}
	if r.up.hits.Load() != 0 {
		t.Fatal("a refused request reached the storage")
	}
}

func TestProxyNotConnected(t *testing.T) {
	r := newRig(t, Config{})
	_, err := r.do("GET", "remote.php/dav/files/agent/a.txt", nil)
	if !errs.Is(err, errs.Auth, "not_connected") {
		t.Fatalf("got %v", err)
	}
	// not_connected is not a stop: the next call asks again.
	if st := conn.Load(r.store, r.now); st.Blocks() {
		t.Fatalf("state %s blocks", st.State)
	}
}

func TestProxyThrottleIsNoLockout(t *testing.T) {
	r := newRig(t, Config{Secret: "pw", PerMinute: 1})
	if _, err := r.do("GET", "remote.php/dav/files/agent/a.txt", nil); err != nil {
		t.Fatal(err)
	}
	_, err := r.do("GET", "remote.php/dav/files/agent/a.txt", nil)
	if !errs.Is(err, errs.RateLimited, "throttle") {
		t.Fatalf("got %v", err)
	}
	if st := conn.Load(r.store, r.now); st.State != conn.Throttle {
		t.Fatalf("state %s", st.State)
	}
}

func TestStorage401StopsUntilNewRevision(t *testing.T) {
	r := newRig(t, Config{Secret: "pw"})
	r.up.status.Store(401)
	write := func(n int64, at time.Time) {
		b, _ := json.Marshal(conn.Revision{Revision: n, ConnectedAt: at})
		os.WriteFile(r.store.Meta("revision"), b, 0o600)
	}
	write(1, r.now.Add(-time.Hour))
	_, err := r.do("GET", "remote.php/dav/files/agent/a.txt", nil)
	if !errs.Is(err, errs.Auth, "stopped") {
		t.Fatalf("got %v", err)
	}
	_, err = r.do("GET", "remote.php/dav/files/agent/a.txt", nil)
	if !errs.Is(err, errs.Auth, "stopped") || r.up.hits.Load() != 1 {
		t.Fatalf("got %v, %d hits", err, r.up.hits.Load())
	}
	// The platform reconnects: within 120 s of connected_at files answers
	// "connecting" and sends nothing, so no request meets the old value.
	write(2, r.now.Add(-10*time.Second))
	_, err = r.do("GET", "remote.php/dav/files/agent/a.txt", nil)
	if !errs.Is(err, errs.Connecting) || r.up.hits.Load() != 1 {
		t.Fatalf("got %v, %d hits", err, r.up.hits.Load())
	}
	// After the window the stop is lifted and the request goes out.
	r.now = r.now.Add(2 * time.Minute)
	r.up.status.Store(200)
	if _, err := r.do("GET", "remote.php/dav/files/agent/a.txt", nil); err != nil {
		t.Fatal(err)
	}
}
