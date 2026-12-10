// Package log writes the --verbose request log. Everything it prints goes
// through Redact, so bearer tokens, JWTs and email addresses never reach the
// terminal or a captured transcript.
package log

import (
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

var (
	bearerRe = regexp.MustCompile(`(?i)bearer\s+[A-Za-z0-9\-._~+/]+=*`)
	jwtRe    = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]*`)
	emailRe  = regexp.MustCompile(`[A-Za-z0-9._%+\-]+(@|%40)[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	// Long opaque path segments are Graph ids; they say nothing useful in a
	// log line and make it unreadable.
	longSegRe = regexp.MustCompile(`^[A-Za-z0-9_\-=+]{24,}$`)
)

// Redact removes bearer tokens, JWTs and email addresses from s.
func Redact(s string) string {
	s = bearerRe.ReplaceAllString(s, "Bearer [redacted]")
	s = jwtRe.ReplaceAllString(s, "[jwt]")
	s = emailRe.ReplaceAllString(s, "[address]")
	return s
}

// ShortPath drops the query string and abbreviates long id segments, then
// redacts what is left.
func ShortPath(p string) string {
	p, _, _ = strings.Cut(p, "?")
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if longSegRe.MatchString(s) {
			segs[i] = s[:6] + "…"
		}
	}
	return Redact(strings.Join(segs, "/"))
}

// Logger prints one line per request. A nil Logger or nil W is silent.
type Logger struct {
	W io.Writer
}

// Request logs method, shortened path, status and duration.
func (l *Logger) Request(method, path string, status int, d time.Duration) {
	if l == nil || l.W == nil {
		return
	}
	fmt.Fprintf(l.W, "files: %s %s -> %d (%s)\n", method, ShortPath(path), status, d.Round(time.Millisecond))
}

// Printf logs a free-form line, redacted.
func (l *Logger) Printf(format string, a ...any) {
	if l == nil || l.W == nil {
		return
	}
	fmt.Fprintln(l.W, "files: "+Redact(fmt.Sprintf(format, a...)))
}
