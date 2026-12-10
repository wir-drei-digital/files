package log

import (
	"strings"
	"testing"
	"time"
)

func TestRedact(t *testing.T) {
	jwt := "eyJhbGciOiJub25lIn0.eyJzdWIiOiJ4In0.c2ln"
	cases := map[string]string{
		"Authorization: Bearer abc.def-ghi_jkl": "Authorization: Bearer [redacted]",
		"token " + jwt + " end":                 "token [jwt] end",
		"/users/office@example.com/messages":    "/users/[address]/messages",
		"/users/office%40example.com/messages":  "/users/[address]/messages",
		"plain text":                            "plain text",
	}
	for in, want := range cases {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShortPath(t *testing.T) {
	id := "AAkALgAAAAAAHYQDEapmEc2byACqAC-EWg0AqJ4LcDj6VUe0dVoYHBhqPwAAAw7wkgAA"
	got := ShortPath("/users/someone@example.com/messages/" + id + "?$select=subject")
	if got != "/users/[address]/messages/AAkALg…" {
		t.Fatalf("got %q", got)
	}
}

func TestLogger(t *testing.T) {
	var b strings.Builder
	l := &Logger{W: &b}
	l.Request("GET", "/me?$select=x", 200, 1500*time.Microsecond)
	l.Printf("sent Bearer secret-token to someone@example.com")
	out := b.String()
	if !strings.Contains(out, "GET /me -> 200 (2ms)") {
		t.Fatalf("request line %q", out)
	}
	if strings.Contains(out, "secret-token") || strings.Contains(out, "someone@example.com") {
		t.Fatalf("not redacted: %q", out)
	}
	var nilLogger *Logger
	nilLogger.Request("GET", "/", 200, 0) // must not panic
	nilLogger.Printf("x")
}
