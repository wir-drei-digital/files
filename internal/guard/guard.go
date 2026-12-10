// Package guard is the shared network layer every HTTP adapter sends
// through. Each adapter registers every route it uses with its kind; the
// guard refuses any request to an unregistered route and any write whose
// kind demands a protection the request does not carry. It answers with
// refused/no_precondition before anything leaves the process.
package guard

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/wir-drei-digital/files/internal/errs"
)

// Route kinds.
const (
	// Read changes nothing.
	Read = "read"
	// Replace overwrites an existing item and must carry a precondition on
	// the target's state: If-Match, or a WebDAV If whose resource is the
	// Destination (or the request URL when there is none).
	Replace = "replace"
	// Create writes a new item and must protect an existing one:
	// Overwrite: F, If-None-Match: *, conflict=error or conflictBehavior=fail.
	Create = "create"
	// Move renames or moves; always protects the target, a precondition on
	// the source is never enough.
	Move = "move"
	// Mkdir makes a folder; MKCOL never overwrites, other methods must
	// carry conflictBehavior=fail.
	Mkdir = "mkdir"
	// Staging writes only to the adapter's own upload area (chunks, an
	// upload folder), never to a user's item.
	Staging = "staging"
	// NativeNoOverwrite is a route the backend cannot overwrite through.
	// It needs Proven: a passed conformance case against the real backend.
	NativeNoOverwrite = "native_no_overwrite"
)

// Route is one registered endpoint.
type Route struct {
	Method string
	// Path matches req.URL.Path (anchored).
	Path *regexp.Regexp
	Kind string
	// Proven marks a NativeNoOverwrite route as tested against the backend.
	Proven bool
	// Check runs extra checks a header cannot show (a JSON body field).
	Check func(*http.Request) error
}

// R builds a route; pattern is anchored.
func R(method, pattern, kind string) Route {
	return Route{Method: method, Path: regexp.MustCompile("^" + pattern + "$"), Kind: kind}
}

// Guard is an http.RoundTripper.
type Guard struct {
	Next   http.RoundTripper
	Routes []Route
	// ProxyMode forbids an Authorization header: in proxy mode the proxy
	// sets credentials, files never does.
	ProxyMode bool
	// Sent counts requests that passed, for tests.
	Sent int
}

func refuse(format string, a ...any) error {
	return errs.New(errs.Refused, "no_precondition").With("why", fmt.Sprintf(format, a...))
}

// RoundTrip checks and forwards.
func (g *Guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := g.Check(req); err != nil {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	g.Sent++
	next := g.Next
	if next == nil {
		next = http.DefaultTransport
	}
	return next.RoundTrip(req)
}

func (g *Guard) route(req *http.Request) *Route {
	for i := range g.Routes {
		r := &g.Routes[i]
		if r.Method == req.Method && r.Path.MatchString(req.URL.Path) {
			return r
		}
	}
	return nil
}

// KindOf returns the kind of the route req goes to, or "" when none matches.
func (g *Guard) KindOf(req *http.Request) string {
	if r := g.route(req); r != nil {
		return r.Kind
	}
	return ""
}

// Writes reports whether a kind changes a user's item. Staging only fills
// the adapter's own upload area and is safe to send again.
func Writes(kind string) bool {
	switch kind {
	case Replace, Create, Move, Mkdir, NativeNoOverwrite:
		return true
	}
	return false
}

// Check returns nil when req may leave.
func (g *Guard) Check(req *http.Request) error {
	if g.ProxyMode && req.Header.Get("Authorization") != "" {
		return refuse("authorization header in proxy mode")
	}
	if err := CheckPath(req); err != nil {
		return err
	}
	route := g.route(req)
	if route == nil {
		return refuse("unregistered route %s", req.Method)
	}
	q := req.URL.Query()
	if strings.EqualFold(q.Get("conflictBehavior"), "replace") || strings.EqualFold(q.Get("@microsoft.graph.conflictBehavior"), "replace") {
		return refuse("conflictBehavior=replace")
	}
	ow := strings.ToUpper(strings.TrimSpace(req.Header.Get("Overwrite")))
	if req.Method == "MOVE" || req.Method == "COPY" {
		if route.Kind != Replace && ow != "F" {
			return refuse("MOVE without Overwrite: F")
		}
	}
	switch route.Kind {
	case Read:
		switch req.Method {
		case http.MethodGet, http.MethodHead, "PROPFIND", "SEARCH", "REPORT", http.MethodOptions:
		default:
			// A POST that only reads (a search body) is registered as Read
			// deliberately; anything else is the adapter's responsibility.
			if req.Method != http.MethodPost {
				return refuse("read route with method %s", req.Method)
			}
		}
	case Staging:
	case Replace:
		// Overwrite: F is stricter than a precondition and always fine; an
		// explicit Overwrite: T is refused even with an If.
		if ow == "T" || (!hasPrecondition(req) && !protectsTarget(req, ow)) {
			return refuse("replace without a precondition on the target")
		}
	case Create:
		if !protectsTarget(req, ow) {
			return refuse("create without protection of an existing target")
		}
	case Move:
		if !protectsTarget(req, ow) {
			return refuse("move without protection of the target")
		}
	case Mkdir:
		if req.Method != "MKCOL" && !conflictFail(q) {
			return refuse("mkdir without conflictBehavior=fail")
		}
	case NativeNoOverwrite:
		if !route.Proven {
			return refuse("native_no_overwrite route not proven")
		}
	default:
		return refuse("unknown route kind %q", route.Kind)
	}
	if route.Check != nil {
		if err := route.Check(req); err != nil {
			return refuse("%s", err.Error())
		}
	}
	return nil
}

// CheckPath refuses a "." or ".." segment and an encoded "/" or "\" in the
// request path, and in the Destination of a MOVE or COPY: staging routes
// check nothing else, and such a path could reach outside them. The test
// proxy uses it too.
func CheckPath(req *http.Request) error {
	paths := []string{req.URL.EscapedPath()}
	if d := req.Header.Get("Destination"); d != "" {
		p, _ := splitURL(d)
		paths = append(paths, p)
	}
	for _, p := range paths {
		low := strings.ToLower(p)
		if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(p, `\`) {
			return refuse("encoded separator in path")
		}
		for _, seg := range strings.Split(p, "/") {
			if seg == "." || seg == ".." || strings.EqualFold(seg, "%2e") || strings.EqualFold(seg, "%2e%2e") ||
				strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.") {
				return refuse("dot segment in path")
			}
		}
	}
	return nil
}

func conflictFail(q map[string][]string) bool {
	for _, k := range []string{"conflictBehavior", "@microsoft.graph.conflictBehavior"} {
		for _, v := range q[k] {
			if strings.EqualFold(v, "fail") {
				return true
			}
		}
	}
	for _, v := range q["conflict"] {
		if strings.EqualFold(v, "error") {
			return true
		}
	}
	return false
}

func protectsTarget(req *http.Request, ow string) bool {
	if req.Method == "MOVE" || req.Method == "COPY" {
		return ow == "F"
	}
	if strings.TrimSpace(req.Header.Get("If-None-Match")) == "*" {
		return true
	}
	return conflictFail(req.URL.Query())
}

var ifTagged = regexp.MustCompile(`<([^>]+)>\s*\(\s*\["[^"]+"\]\s*\)`)

// hasPrecondition: If-Match with a real tag, or a WebDAV If with an entity
// tag on the resource being replaced (Destination for MOVE, else the URL).
func hasPrecondition(req *http.Request) bool {
	if m := strings.TrimSpace(req.Header.Get("If-Match")); m != "" && m != "*" {
		return true
	}
	h := req.Header.Get("If")
	if h == "" {
		return false
	}
	target := req.Header.Get("Destination")
	if target == "" {
		target = req.URL.String()
	}
	for _, m := range ifTagged.FindAllStringSubmatch(h, -1) {
		if sameResource(m[1], target, req) {
			return true
		}
	}
	return false
}

// sameResource compares two URLs (absolute or path-only) by path, and by
// host when both carry one.
func sameResource(a, b string, req *http.Request) bool {
	pa, ha := splitURL(a)
	pb, hb := splitURL(b)
	if ha != "" && hb != "" && !strings.EqualFold(ha, hb) {
		return false
	}
	return strings.TrimSuffix(pa, "/") == strings.TrimSuffix(pb, "/")
}

func splitURL(s string) (path, host string) {
	if i := strings.Index(s, "://"); i >= 0 {
		rest := s[i+3:]
		host, path, _ = strings.Cut(rest, "/")
		return "/" + path, host
	}
	return s, ""
}
