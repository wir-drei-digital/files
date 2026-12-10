// Package httpx is the one HTTP client every adapter sends through. Around
// the guard it enforces what the spec asks of the connection:
//
//   - requests go only to the account's own address, over HTTPS;
//   - no redirect is followed;
//   - after a 401 no authenticated request leaves for the account any more
//     (auth/stopped, remembered in .files/connection.json), until a sign-in
//     or, in proxy mode, a newer connection revision lifts it; within 120 s
//     of connected_at the proxy may not have the credential yet, so a 401
//     there is "connecting", not a stop;
//   - a 429 from a storage that locks out addresses is a remembered lockout;
//     a 429 marked by the proxy is only a throttle;
//   - replies the proxy makes itself (x-proxy-reply) map to their kinds;
//   - 10 s to connect, and a request ends once no byte flows for 30 s; only
//     the final step of an upload waits up to 240 s for its reply;
//   - a write whose request left but whose reply did not arrive is
//     outcome_unknown, never a plain network error.
package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wir-drei-digital/files/internal/conn"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/guard"
	"github.com/wir-drei-digital/files/internal/log"
)

// Timeouts; variables so tests can shorten them.
var (
	ConnectTimeout = 10 * time.Second
	IdleTimeout    = 30 * time.Second
	LongReply      = 240 * time.Second
	// DefaultThrottle applies when a throttle carries no Retry-After.
	DefaultThrottle = 60 * time.Second
	// MaxThrottle caps a Retry-After.
	MaxThrottle = time.Hour
)

// ProxyReplyHeader marks a reply the proxy made itself.
const ProxyReplyHeader = "x-proxy-reply"

// Signer adds the credential to a request (local mode only).
type Signer interface {
	Sign(*http.Request) error
}

// Policy is what a storage needs from the connection.
type Policy struct {
	// StopOn401 stops the account after the first 401 (Nextcloud, kDrive:
	// they block an address after a dozen failed attempts). Without it a
	// 401 ends with reconnect_required and is not remembered (Microsoft).
	StopOn401 bool
	// LockoutOn429 is how long a 429 from the storage blocks the account
	// (Nextcloud: 30 minutes). Zero treats a 429 as a throttle.
	LockoutOn429 time.Duration
}

// Options build a Client.
type Options struct {
	// Base is the account's address; every request must go to its host.
	Base string
	// Routes are the adapter's registered routes.
	Routes []guard.Route
	// Signer adds the credential; must be nil in proxy mode.
	Signer Signer
	Proxy  bool
	// AllowCustomBase permits a base that is not HTTPS (tests).
	AllowCustomBase bool
	Policy          Policy
	// Store holds connection.json and the revision.
	Store *copies.Store
	Now   func() time.Time
	Log   *log.Logger
	// UserAgent names files and its version.
	UserAgent string
	// Transport replaces the network transport (tests); the guard still
	// wraps it.
	Transport http.RoundTripper
}

// Client sends requests for one account.
type Client struct {
	base   *url.URL
	guard  *guard.Guard
	signer Signer
	proxy  bool
	policy Policy
	store  *copies.Store
	now    func() time.Time
	log    *log.Logger
	ua     string
	hc     *http.Client
}

// New checks the options and builds the client.
func New(o Options) (*Client, error) {
	u, err := url.Parse(o.Base)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errs.New(errs.Usage, "").Msg("the account's server is not a valid address")
	}
	if u.Scheme != "https" && !o.AllowCustomBase {
		return nil, errs.New(errs.Usage, "").Msg("the account's server must use https")
	}
	if o.Proxy && o.Signer != nil {
		return nil, errs.New(errs.Usage, "").Msg("proxy mode holds no credential")
	}
	if o.Store == nil {
		return nil, errors.New("httpx: no store")
	}
	next := o.Transport
	if next == nil {
		next = &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:   ConnectTimeout,
			ForceAttemptHTTP2:     !o.Proxy, // the proxy speaks HTTP/1.1
			MaxIdleConnsPerHost:   4,
			IdleConnTimeout:       90 * time.Second,
			ExpectContinueTimeout: time.Second,
		}
	}
	g := &guard.Guard{Next: next, Routes: o.Routes, ProxyMode: o.Proxy}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	ua := o.UserAgent
	if ua == "" {
		ua = "files"
	}
	return &Client{
		base: u, guard: g, signer: o.Signer, proxy: o.Proxy, policy: o.Policy,
		store: o.Store, now: now, log: o.Log, ua: ua,
		hc: &http.Client{
			Transport: g,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Base returns the account's address.
func (c *Client) Base() *url.URL { u := *c.base; return &u }

// URL joins an escaped path onto the base.
func (c *Client) URL(escapedPath string) string {
	return strings.TrimSuffix(c.base.String(), "/") + "/" + strings.TrimPrefix(escapedPath, "/")
}

// Guard returns the guard, for tests that check refusals.
func (c *Client) Guard() *guard.Guard { return c.guard }

// ReqOpt changes how one request is sent.
type ReqOpt func(*reqOpts)

type reqOpts struct{ replyWait time.Duration }

// WaitLong lets the final step of an upload wait up to 240 s for its reply.
func WaitLong() ReqOpt { return func(o *reqOpts) { o.replyWait = LongReply } }

var errIdle = errors.New("no byte flowed in time")

// Do sends req. On success the caller owns resp.Body. Replies the
// connection rules decide (401, 429, proxy replies) come back as errors;
// every other status is the adapter's to interpret (see StatusError).
func (c *Client) Do(req *http.Request, opts ...ReqOpt) (*http.Response, error) {
	o := reqOpts{replyWait: IdleTimeout}
	for _, f := range opts {
		f(&o)
	}
	if !sameOrigin(req.URL, c.base) {
		closeBody(req)
		return nil, errs.New(errs.Refused, "no_precondition").With("why", "request to another address than the account's")
	}
	if err := c.precheck(); err != nil {
		closeBody(req)
		return nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	if c.signer != nil {
		if err := c.signer.Sign(req); err != nil {
			closeBody(req)
			return nil, err
		}
	}
	kind := c.guard.KindOf(req)
	write := guard.Writes(kind)

	parent := req.Context()
	ctx, cancel := context.WithCancelCause(parent)
	wd := &watchdog{cancel: cancel}
	var sent bool
	var mu sync.Mutex
	trace := &httptrace.ClientTrace{
		WroteHeaders: func() { mu.Lock(); sent = true; mu.Unlock() },
	}
	ctx = httptrace.WithClientTrace(ctx, trace)
	req = req.WithContext(ctx)
	if req.Body != nil && req.Body != http.NoBody {
		wd.arm(IdleTimeout)
		body := req.Body
		req.Body = &watchedBody{r: body, c: body, wd: wd, idle: IdleTimeout, done: o.replyWait}
		if gb := req.GetBody; gb != nil {
			req.GetBody = func() (io.ReadCloser, error) {
				b, err := gb()
				if err != nil {
					return nil, err
				}
				return &watchedBody{r: b, c: b, wd: wd, idle: IdleTimeout, done: o.replyWait}, nil
			}
		}
	} else {
		wd.arm(o.replyWait)
	}
	start := c.now()
	resp, err := c.hc.Do(req)
	if err != nil {
		wd.stop()
		cause := context.Cause(ctx)
		cancel(nil)
		if e := errs.As(err); e != nil {
			return nil, e
		}
		mu.Lock()
		wasSent := sent
		mu.Unlock()
		if write && wasSent {
			return nil, errs.New(errs.OutcomeUnknown, "")
		}
		if errors.Is(cause, errIdle) {
			return nil, errs.New(errs.Transport, "timeout")
		}
		if parent.Err() != nil {
			return nil, context.Canceled
		}
		return nil, errs.New(errs.Transport, "network")
	}
	c.log.Printf("%s %s -> %d (%s)", req.Method, kind, resp.StatusCode, c.now().Sub(start).Round(time.Millisecond))
	wd.arm(IdleTimeout)
	resp.Body = &watchedBody{r: resp.Body, c: resp.Body, wd: wd, idle: IdleTimeout, done: IdleTimeout, release: func() { cancel(nil) }}
	if err := c.after(resp); err != nil {
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

func sameOrigin(u, base *url.URL) bool {
	return strings.EqualFold(u.Scheme, base.Scheme) && strings.EqualFold(u.Host, base.Host)
}

// precheck refuses before anything leaves while the account is stopped,
// connecting, locked out or throttled. In proxy mode a newer connection
// lifts a stop once its connected_at lies the connecting window back.
func (c *Client) precheck() error {
	now := c.now()
	stored := conn.Load(c.store, now)
	st := conn.Effective(c.store, c.proxy, now)
	if stored.State != st.State && st.State == conn.Connected {
		_ = conn.Save(c.store, st)
	}
	switch st.State {
	case conn.Stopped:
		return errs.New(errs.Auth, "stopped")
	case conn.Connecting:
		return errs.New(errs.Connecting, "")
	case conn.Lockout:
		return errs.New(errs.RateLimited, "lockout").With("until", st.Until.UTC().Format(time.RFC3339))
	case conn.Throttle:
		return errs.New(errs.RateLimited, "throttle").With("until", st.Until.UTC().Format(time.RFC3339))
	}
	return nil
}

// after applies the connection rules to a reply.
func (c *Client) after(resp *http.Response) error {
	now := c.now()
	if c.proxy {
		switch strings.ToLower(strings.TrimSpace(resp.Header.Get(ProxyReplyHeader))) {
		case "":
		case "refused":
			return errs.New(errs.ProxyRefused, "")
		case "throttled":
			until := now.Add(retryAfter(resp, now))
			return c.raise(conn.State{State: conn.Throttle, Until: until, Since: now})
		case "not_connected":
			r, _ := conn.ReadRevision(c.store)
			return c.raise(conn.State{State: conn.NotConnected, Since: now, Revision: r.Revision, ConnectionID: r.ConnectionID})
		default:
			return errs.New(errs.ProxyRefused, "").With("reply", "unknown")
		}
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return c.on401(now)
	case http.StatusTooManyRequests:
		if c.policy.LockoutOn429 > 0 {
			return c.raise(conn.State{State: conn.Lockout, Until: now.Add(c.policy.LockoutOn429), Since: now})
		}
		return c.raise(conn.State{State: conn.Throttle, Until: now.Add(retryAfter(resp, now)), Since: now})
	}
	// Any other reply proves the credential works again.
	if st := conn.Load(c.store, now); st.State != conn.Connected && !st.Blocks() {
		_ = conn.Save(c.store, conn.State{State: conn.Connected})
	}
	return nil
}

func (c *Client) on401(now time.Time) error {
	if !c.policy.StopOn401 {
		return errs.New(errs.Auth, "reconnect_required")
	}
	var rev conn.Revision
	if c.proxy {
		var ok bool
		rev, ok = conn.ReadRevision(c.store)
		if ok && !rev.ConnectedAt.IsZero() && now.Sub(rev.ConnectedAt) < conn.ConnectingWindow {
			return c.raise(conn.State{State: conn.Connecting, Until: rev.ConnectedAt.Add(conn.ConnectingWindow),
				Revision: rev.Revision, ConnectionID: rev.ConnectionID, Since: now})
		}
	}
	return c.raise(conn.State{State: conn.Stopped, Revision: rev.Revision, ConnectionID: rev.ConnectionID, Since: now})
}

// raise remembers a state unless a stronger one is in force (a parallel
// request may have stopped the account already) and returns the error of
// the state now in force.
func (c *Client) raise(want conn.State) error {
	return stateError(conn.Raise(c.store, want, c.now()))
}

func stateError(st conn.State) error {
	until := st.Until.UTC().Format(time.RFC3339)
	switch st.State {
	case conn.Stopped:
		return errs.New(errs.Auth, "stopped")
	case conn.Lockout:
		return errs.New(errs.RateLimited, "lockout").With("until", until)
	case conn.Throttle:
		return errs.New(errs.RateLimited, "throttle").With("until", until)
	case conn.Connecting:
		return errs.New(errs.Connecting, "")
	case conn.NotConnected:
		return errs.New(errs.Auth, "not_connected")
	}
	return errs.New(errs.Auth, "reconnect_required")
}

func retryAfter(resp *http.Response, now time.Time) time.Duration {
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return DefaultThrottle
	}
	d := DefaultThrottle
	if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
		if n > int64(MaxThrottle/time.Second) {
			return MaxThrottle
		}
		d = time.Duration(n) * time.Second
	} else if strings.Trim(v, "0123456789") == "" {
		return MaxThrottle // digits beyond int64
	} else if t, err := http.ParseTime(v); err == nil && t.After(now) {
		d = t.Sub(now)
	}
	if d > MaxThrottle {
		d = MaxThrottle
	}
	return d
}

// Status maps a reply the adapter did not expect, knowing from the route
// whether the request wrote.
func (c *Client) Status(resp *http.Response) error {
	write := false
	if resp.Request != nil {
		write = guard.Writes(c.guard.KindOf(resp.Request))
	}
	return StatusError(resp, write)
}

// StatusError maps a reply the adapter did not expect. On a write, a 5xx
// may hide an arrived write, so it is outcome_unknown and the journal
// clears it up on the next call.
func StatusError(resp *http.Response, write bool) error {
	code := resp.StatusCode
	switch {
	case code == http.StatusForbidden:
		return errs.New(errs.Forbidden, "")
	case code == http.StatusNotFound:
		return errs.New(errs.NotFound, "")
	case code == http.StatusPreconditionFailed:
		return errs.New(errs.Changed, "")
	case code == http.StatusLocked:
		return errs.New(errs.Locked, "lock")
	case code == http.StatusInsufficientStorage:
		return errs.New(errs.NoRemoteRoom, "")
	case code >= 500 && write:
		return errs.New(errs.OutcomeUnknown, "").With("status", code)
	case code >= 500:
		e := errs.New(errs.Server, "status")
		e.Status = code
		return e
	}
	e := errs.New(errs.Server, "unexpected").Msg("%s", fmt.Sprintf("unexpected reply %d", code))
	e.Status = code
	return e
}

// watchdog cancels the request when its timer runs out.
type watchdog struct {
	mu     sync.Mutex
	t      *time.Timer
	cancel context.CancelCauseFunc
	done   bool
}

func (w *watchdog) arm(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.done {
		return
	}
	if w.t == nil {
		w.t = time.AfterFunc(d, func() { w.cancel(errIdle) })
		return
	}
	w.t.Reset(d)
}

func (w *watchdog) stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.done = true
	if w.t != nil {
		w.t.Stop()
	}
}

// watchedBody re-arms the watchdog on every byte; at EOF it arms "done"
// (the wait for the reply after an upload, or nothing more after a read).
type watchedBody struct {
	r       io.Reader
	c       io.Closer
	wd      *watchdog
	idle    time.Duration
	done    time.Duration
	release func()
	once    sync.Once
}

func (b *watchedBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if n > 0 {
		b.wd.arm(b.idle)
	}
	if err == io.EOF {
		b.wd.arm(b.done)
	}
	return n, err
}

func (b *watchedBody) Close() error {
	err := b.c.Close()
	if b.release != nil {
		b.once.Do(func() { b.wd.stop(); b.release() })
	}
	return err
}
