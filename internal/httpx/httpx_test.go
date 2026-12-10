package httpx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/conn"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/guard"
)

var routes = []guard.Route{
	guard.R("GET", "/dav/.*", guard.Read),
	guard.R("PUT", "/dav/.*", guard.Create),
}

type basic struct{}

func (basic) Sign(r *http.Request) error { r.SetBasicAuth("agent", "secret"); return nil }

type env struct {
	t      *testing.T
	srv    *httptest.Server
	hits   atomic.Int32
	store  *copies.Store
	now    time.Time
	handle func(w http.ResponseWriter, r *http.Request)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{t: t, now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	e.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		if e.handle != nil {
			e.handle(w, r)
			return
		}
		io.WriteString(w, "ok")
	}))
	t.Cleanup(e.srv.Close)
	st, err := copies.Open(t.TempDir(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	e.store = st
	return e
}

func (e *env) client(proxy bool, p Policy) *Client {
	e.t.Helper()
	o := Options{Base: e.srv.URL, Routes: routes, Proxy: proxy, AllowCustomBase: true, Policy: p,
		Store: e.store, Now: func() time.Time { return e.now }}
	if !proxy {
		o.Signer = basic{}
	}
	c, err := New(o)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *env) get(c *Client, path string) (*http.Response, error) {
	req, _ := http.NewRequest("GET", c.URL(path), nil)
	resp, err := c.Do(req)
	if err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	return resp, err
}

func (e *env) revision(n int64, at time.Time) {
	b, _ := json.Marshal(conn.Revision{Revision: n, ConnectedAt: at})
	if err := os.WriteFile(e.store.Meta("revision"), b, 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func want(t *testing.T, err error, kind string, reason ...string) {
	t.Helper()
	if !errs.Is(err, kind, reason...) {
		t.Fatalf("want %s %v, got %v", kind, reason, err)
	}
}

var nc = Policy{StopOn401: true, LockoutOn429: 30 * time.Minute}

func TestOnlyTheAccountsAddress(t *testing.T) {
	e := newEnv(t)
	if _, err := New(Options{Base: "http://cloud.example.ch", Store: e.store}); err == nil {
		t.Fatal("plain http accepted without AllowCustomBase")
	}
	if _, err := New(Options{Base: "https://cloud.example.ch", Store: e.store, Proxy: true, Signer: basic{}}); err == nil {
		t.Fatal("proxy mode accepted a signer")
	}
	c := e.client(false, nc)
	req, _ := http.NewRequest("GET", "https://elsewhere.example/dav/a", nil)
	_, err := c.Do(req)
	want(t, err, errs.Refused, "no_precondition")
	if e.hits.Load() != 0 {
		t.Fatal("request left")
	}
}

func TestSignerOnlyInLocalMode(t *testing.T) {
	e := newEnv(t)
	var auth string
	e.handle = func(w http.ResponseWriter, r *http.Request) { auth = r.Header.Get("Authorization") }
	if _, err := e.get(e.client(false, nc), "dav/a"); err != nil || auth == "" {
		t.Fatalf("local: err %v auth %q", err, auth)
	}
	c := e.client(true, nc)
	req, _ := http.NewRequest("GET", c.URL("dav/a"), nil)
	req.Header.Set("Authorization", "Basic eA==")
	_, err := c.Do(req)
	want(t, err, errs.Refused, "no_precondition")
}

func TestStopAfter401(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }
	c := e.client(false, nc)
	_, err := e.get(c, "dav/a")
	want(t, err, errs.Auth, "stopped")
	_, err = e.get(c, "dav/a")
	want(t, err, errs.Auth, "stopped")
	if e.hits.Load() != 1 {
		t.Fatalf("after a 401, %d requests reached the storage", e.hits.Load())
	}
	// A new client (another call) remembers the stop.
	_, err = e.get(e.client(false, nc), "dav/a")
	want(t, err, errs.Auth, "stopped")
	if e.hits.Load() != 1 {
		t.Fatal("the stop was not remembered")
	}
}

func TestMicrosoft401IsNotRemembered(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }
	c := e.client(false, Policy{})
	_, err := e.get(c, "dav/a")
	want(t, err, errs.Auth, "reconnect_required")
	_, err = e.get(c, "dav/a")
	want(t, err, errs.Auth, "reconnect_required")
	if e.hits.Load() != 2 {
		t.Fatal("a 401 without StopOn401 must not stop the account")
	}
}

func TestProxy401ConnectingThenStopThenRevision(t *testing.T) {
	e := newEnv(t)
	status := 401
	e.handle = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }
	c := e.client(true, nc)
	e.revision(3, e.now.Add(-30*time.Second))
	_, err := e.get(c, "dav/a")
	want(t, err, errs.Connecting)
	// Still within the window: answered without a request.
	_, err = e.get(c, "dav/a")
	want(t, err, errs.Connecting)
	if e.hits.Load() != 1 {
		t.Fatalf("within the connecting window %d requests went out", e.hits.Load())
	}
	// Past the window a 401 stops.
	e.now = e.now.Add(3 * time.Minute)
	_, err = e.get(c, "dav/a")
	want(t, err, errs.Auth, "stopped")
	_, err = e.get(c, "dav/a")
	want(t, err, errs.Auth, "stopped")
	if e.hits.Load() != 2 {
		t.Fatal("the stop let a request through")
	}
	if st := conn.Effective(e.store, true, e.now); st.State != conn.Stopped {
		t.Fatalf("effective %s", st.State)
	}
	// A newer revision lifts the stop only once connected_at lies 120 s back.
	status = 200
	e.revision(4, e.now)
	_, err = e.get(c, "dav/a")
	want(t, err, errs.Connecting)
	if e.hits.Load() != 2 {
		t.Fatal("a fresh revision let a request through")
	}
	e.now = e.now.Add(121 * time.Second)
	if _, err := e.get(c, "dav/a"); err != nil {
		t.Fatal(err)
	}
	if st := conn.Load(e.store, e.now); st.State != conn.Connected {
		t.Fatalf("state %s after a successful reply", st.State)
	}
}

func TestNewConnectionIDLiftsStop(t *testing.T) {
	e := newEnv(t)
	conn.Save(e.store, conn.State{State: conn.Stopped, Revision: 5, ConnectionID: "a"})
	b, _ := json.Marshal(conn.Revision{Revision: 1, ConnectionID: "b", ConnectedAt: e.now.Add(-time.Hour)})
	os.WriteFile(e.store.Meta("revision"), b, 0o600)
	if _, err := e.get(e.client(true, nc), "dav/a"); err != nil {
		t.Fatalf("a new connection with a lower revision did not lift the stop: %v", err)
	}
}

func TestWeakerStateNeverReplacesAStop(t *testing.T) {
	for _, reply := range []string{"not_connected", "throttled"} {
		e := newEnv(t)
		e.handle = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(ProxyReplyHeader, reply)
			w.WriteHeader(429)
		}
		c := e.client(true, nc)
		// A parallel request got a 401 after this one left.
		e.revision(1, e.now.Add(-time.Hour))
		req, _ := http.NewRequest("GET", c.URL("dav/a"), nil)
		conn.Save(e.store, conn.State{State: conn.Stopped, Revision: 1})
		resp, err := c.hc.Do(req) // bypass precheck: the request was already in flight
		if err != nil {
			t.Fatal(err)
		}
		err = c.after(resp)
		resp.Body.Close()
		want(t, err, errs.Auth, "stopped")
		if st := conn.Load(e.store, e.now); st.State != conn.Stopped {
			t.Fatalf("%s replaced the stop with %s", reply, st.State)
		}
	}
	// A short throttle never shortens a lockout.
	e := newEnv(t)
	conn.Save(e.store, conn.State{State: conn.Lockout, Until: e.now.Add(30 * time.Minute)})
	conn.Raise(e.store, conn.State{State: conn.Throttle, Until: e.now.Add(5 * time.Second)}, e.now)
	if st := conn.Load(e.store, e.now); st.State != conn.Lockout {
		t.Fatalf("lockout replaced by %s", st.State)
	}
}

func TestRetryAfterIsCapped(t *testing.T) {
	e := newEnv(t)
	for _, v := range []string{"99999999999999999999", "31536000"} {
		resp := &http.Response{Header: http.Header{"Retry-After": {v}}}
		if d := retryAfter(resp, e.now); d != MaxThrottle {
			t.Fatalf("Retry-After %s gave %s", v, d)
		}
	}
}

func TestUserinfoInAddressRefused(t *testing.T) {
	e := newEnv(t)
	if _, err := New(Options{Base: "https://u:p@cloud.example.ch", Store: e.store}); err == nil {
		t.Fatal("an address with userinfo was accepted")
	}
}

func TestLocalStopIgnoresRevision(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) }
	c := e.client(false, nc)
	e.get(c, "dav/a")
	e.revision(9, e.now)
	_, err := e.get(c, "dav/a")
	want(t, err, errs.Auth, "stopped")
}

func TestStorage429IsLockout(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }
	c := e.client(true, nc)
	_, err := e.get(c, "dav/a")
	want(t, err, errs.RateLimited, "lockout")
	_, err = e.get(c, "dav/a")
	want(t, err, errs.RateLimited, "lockout")
	if e.hits.Load() != 1 {
		t.Fatal("lockout let a request through")
	}
	e.now = e.now.Add(31 * time.Minute)
	if _, err := e.get(c, "dav/a"); !errs.Is(err, errs.RateLimited, "lockout") || e.hits.Load() != 2 {
		t.Fatalf("after the lockout the next request should go out: %v", err)
	}
}

func TestProxyThrottleIsNeverALockout(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(ProxyReplyHeader, "throttled")
		w.Header().Set("Retry-After", "20")
		w.WriteHeader(429)
	}
	c := e.client(true, nc)
	_, err := e.get(c, "dav/a")
	want(t, err, errs.RateLimited, "throttle")
	if until := errs.As(err).Details["until"]; until != e.now.Add(20*time.Second).Format(time.RFC3339) {
		t.Fatalf("until %v", until)
	}
	if st := conn.Load(e.store, e.now); st.State != conn.Throttle {
		t.Fatalf("state %s", st.State)
	}
}

func TestProxyReplies(t *testing.T) {
	for _, tc := range []struct{ reply, kind, reason string }{
		{"refused", errs.ProxyRefused, ""},
		{"not_connected", errs.Auth, "not_connected"},
	} {
		e := newEnv(t)
		e.handle = func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(ProxyReplyHeader, tc.reply)
			w.WriteHeader(403)
		}
		_, err := e.get(e.client(true, nc), "dav/a")
		if tc.reason == "" {
			want(t, err, tc.kind)
		} else {
			want(t, err, tc.kind, tc.reason)
		}
	}
}

func TestProxyHeaderIgnoredInLocalMode(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(ProxyReplyHeader, "throttled")
		w.WriteHeader(429)
	}
	_, err := e.get(e.client(false, nc), "dav/a")
	want(t, err, errs.RateLimited, "lockout")
}

func TestNoRedirects(t *testing.T) {
	e := newEnv(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect followed")
	}))
	defer other.Close()
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/dav/b", http.StatusFound)
	}
	resp, err := e.get(e.client(false, nc), "dav/a")
	if err != nil || resp.StatusCode != http.StatusFound {
		t.Fatalf("resp %v err %v", resp, err)
	}
}

func shortTimeouts(t *testing.T) {
	idle, long := IdleTimeout, LongReply
	IdleTimeout, LongReply = 100*time.Millisecond, 2*time.Second
	t.Cleanup(func() { IdleTimeout, LongReply = idle, long })
}

func TestSilentReplyTimesOut(t *testing.T) {
	shortTimeouts(t)
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) { time.Sleep(400 * time.Millisecond) }
	_, err := e.get(e.client(false, nc), "dav/a")
	want(t, err, errs.Transport, "timeout")
}

func put(c *Client, path string, opts ...ReqOpt) (*http.Response, error) {
	req, _ := http.NewRequest("PUT", c.URL(path), strings.NewReader("hello"))
	req.Header.Set("If-None-Match", "*")
	resp, err := c.Do(req, opts...)
	if err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	return resp, err
}

func TestLostWriteReplyIsOutcomeUnknown(t *testing.T) {
	shortTimeouts(t)
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(400 * time.Millisecond)
	}
	_, err := put(e.client(false, nc), "dav/a")
	want(t, err, errs.OutcomeUnknown)
}

func TestFinalStepWaitsLong(t *testing.T) {
	shortTimeouts(t)
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		time.Sleep(400 * time.Millisecond)
		w.WriteHeader(201)
	}
	resp, err := put(e.client(false, nc), "dav/a", WaitLong())
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("resp %v err %v", resp, err)
	}
}

func TestStalledDownloadEnds(t *testing.T) {
	shortTimeouts(t)
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		time.Sleep(time.Second)
	}
	c := e.client(false, nc)
	req, _ := http.NewRequest("GET", c.URL("dav/a"), nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	start := time.Now()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("a stalled body read to the end")
	}
	if time.Since(start) > 800*time.Millisecond {
		t.Fatal("the idle timeout did not end the read")
	}
}

func TestSlowButFlowingDownloadLives(t *testing.T) {
	shortTimeouts(t)
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 6; i++ {
			w.Write([]byte("x"))
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond)
		}
	}
	resp, err := e.get(e.client(false, nc), "dav/a")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("resp %v err %v", resp, err)
	}
}

func TestInterruptIsCanceled(t *testing.T) {
	e := newEnv(t)
	e.handle = func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) }
	c := e.client(false, nc)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", c.URL("dav/a"), nil)
	if _, err := c.Do(req); err != context.Canceled {
		t.Fatalf("got %v", err)
	}
}

func TestWrite5xxIsOutcomeUnknown(t *testing.T) {
	resp := &http.Response{StatusCode: 502}
	want(t, StatusError(resp, true), errs.OutcomeUnknown)
	e := errs.As(StatusError(resp, false))
	if e.Kind != errs.Server || e.Reason() != "status" || e.Status != 502 {
		t.Fatalf("got %+v", e)
	}
}
