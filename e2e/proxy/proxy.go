// Package proxy is the small test proxy for files' proxy mode. It stands
// where a platform's proxy stands: files sends without a credential, the
// proxy adds it, enforces its own rules for Nextcloud and answers in its
// own name with x-proxy-reply (refused, throttled, not_connected).
//
// It is a test fixture, not a product: the e2e tests run the proxyonly
// build through it against Nextcloud in Docker. Inside a sandbox the real
// storage's name resolves to the proxy, so Destination and If carry the
// real host; here the client talks to the proxy's own address, and the
// proxy rewrites that host in Destination and If to the upstream's.
package proxy

import (
	"github.com/wir-drei-digital/files/internal/guard"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config of the proxy.
type Config struct {
	// Upstream is the storage's real address.
	Upstream *url.URL
	// Login and Secret are the credential the proxy adds (an app password).
	// An empty Secret means the connection is not set up: not_connected.
	Login, Secret string
	// PerMinute caps requests per minute; 0 means no cap.
	PerMinute int
	// Transport reaches the upstream (tests); nil is the default.
	Transport http.RoundTripper
	Now       func() time.Time
}

// Proxy is an http.Handler.
type Proxy struct {
	cfg     Config
	rp      *httputil.ReverseProxy
	allowed []*regexp.Regexp

	mu     sync.Mutex
	window time.Time
	count  int
}

// New builds the proxy.
func New(cfg Config) *Proxy {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	login := regexp.QuoteMeta(url.PathEscape(cfg.Login))
	p := &Proxy{cfg: cfg, allowed: []*regexp.Regexp{
		// The login's own files and its own upload area; nothing else of the
		// DAV tree, never another user's.
		regexp.MustCompile(`^/remote\.php/dav/files/` + login + `(/.*)?$`),
		regexp.MustCompile(`^/remote\.php/dav/uploads/` + login + `(/.*)?$`),
		regexp.MustCompile(`^/status\.php$`),
		regexp.MustCompile(`^/ocs/v[12]\.php/cloud/capabilities$`),
	}}
	p.rp = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			in := r.In.Host
			r.SetURL(cfg.Upstream)
			r.Out.Host = cfg.Upstream.Host
			for _, h := range []string{"Destination", "If"} {
				if v := r.Out.Header.Get(h); v != "" {
					r.Out.Header.Set(h, rehost(v, in, cfg.Upstream))
				}
			}
			r.Out.SetBasicAuth(cfg.Login, cfg.Secret)
		},
		Transport: cfg.Transport,
	}
	return p
}

// rehost replaces scheme://in with the upstream's scheme://host.
func rehost(v, in string, up *url.URL) string {
	for _, scheme := range []string{"http://", "https://"} {
		v = strings.ReplaceAll(v, scheme+in, up.Scheme+"://"+up.Host)
	}
	return v
}

// reply answers in the proxy's own name.
func reply(w http.ResponseWriter, kind string, code int) {
	w.Header().Set("x-proxy-reply", kind)
	w.WriteHeader(code)
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The client never holds a credential; one that brings its own is
	// refused, so it cannot reach the storage around the proxy's rules.
	if r.Header.Get("Authorization") != "" {
		reply(w, "refused", http.StatusForbidden)
		return
	}
	if !p.allows(r) {
		reply(w, "refused", http.StatusForbidden)
		return
	}
	if p.cfg.Secret == "" {
		reply(w, "not_connected", http.StatusUnauthorized)
		return
	}
	if wait, ok := p.take(); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		reply(w, "throttled", http.StatusTooManyRequests)
		return
	}
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) allows(r *http.Request) bool {
	// Dot segments and encoded separators would let a path that matches
	// the allowlist resolve to another endpoint on the storage.
	if guard.CheckPath(r) != nil {
		return false
	}
	path := r.URL.EscapedPath()
	// Search runs at the DAV root; Nextcloud limits its scope to the
	// signed-in user's files.
	if r.Method == "SEARCH" && path == "/remote.php/dav/" {
		return true
	}
	ok := false
	for _, re := range p.allowed {
		if re.MatchString(path) {
			ok = true
			break
		}
	}
	if !ok {
		return false
	}
	// Deleting is for people; only the adapter's own upload area may be
	// cleaned up.
	if r.Method == http.MethodDelete && !strings.HasPrefix(path, "/remote.php/dav/uploads/") {
		return false
	}
	if d := r.Header.Get("Destination"); d != "" {
		u, err := url.Parse(d)
		if err != nil || !strings.HasPrefix(u.EscapedPath(), "/remote.php/dav/files/"+url.PathEscape(p.cfg.Login)+"/") {
			return false
		}
	}
	return true
}

// take counts one request in the current minute.
func (p *Proxy) take() (time.Duration, bool) {
	if p.cfg.PerMinute <= 0 {
		return 0, true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.cfg.Now()
	if now.Sub(p.window) >= time.Minute {
		p.window, p.count = now, 0
	}
	if p.count >= p.cfg.PerMinute {
		return time.Minute - now.Sub(p.window), false
	}
	p.count++
	return 0, true
}
