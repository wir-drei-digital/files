// Package errs is the error contract of files: every failure that ends a
// call is one *Error with a stable kind and, where callers must tell cases
// apart, a reason in details.reason. Kinds and reasons are public API;
// messages are not.
package errs

import (
	"errors"
	"fmt"
)

// Kinds.
const (
	Auth            = "auth"
	ConsentRequired = "consent_required"
	Connecting      = "connecting"
	Changed         = "changed"
	Exists          = "exists"
	Gone            = "gone"
	Locked          = "locked"
	Forbidden       = "forbidden"
	ProxyRefused    = "proxy_refused"
	Server          = "server"
	Transport       = "transport"
	Busy            = "busy"
	OutcomeUnknown  = "outcome_unknown"
	LocalBusy       = "local_busy"
	NoLocalRoom     = "no_local_room"
	RateLimited     = "rate_limited"
	NoRemoteRoom    = "no_remote_room"
	NotFound        = "not_found"
	NoFolder        = "no_folder"
	InvalidName     = "invalid_name"
	Incomplete      = "incomplete"
	Refused         = "refused"
	Usage           = "usage"
)

// Reasons per kind. A kind without an entry has no reason.
var Reasons = map[string][]string{
	Auth:        {"not_connected", "reconnect_required", "stopped"},
	Gone:        {"deleted", "moved"},
	Locked:      {"editing", "lock", "checkout"},
	Server:      {"status", "unexpected"},
	Transport:   {"timeout", "network"},
	Busy:        {"copy_locked", "version_unstable"},
	LocalBusy:   {"open_file", "pending_local_move"},
	RateLimited: {"lockout", "throttle"},
	InvalidName: {"collision", "reserved", "encoding", "rejected"},
	Refused: {
		"read_only", "side_copy", "other_account", "sync_folder", "checkout_required",
		"no_precondition", "too_large", "root", "cross_root", "force_required",
		"move_disabled", "local_target_taken", "local_rename", "not_same_item",
		"copies_budget", "modified_copy", "not_yet", "unmerged_side", "proxy_mode", "proxyonly_build",
	},
}

// Kinds lists every kind, in contract order.
var Kinds = []string{
	Auth, ConsentRequired, Connecting, Changed, Exists, Gone, Locked, Forbidden,
	ProxyRefused, Server, Transport, Busy, OutcomeUnknown, LocalBusy, NoLocalRoom,
	RateLimited, NoRemoteRoom, NotFound, NoFolder, InvalidName, Incomplete, Refused, Usage,
}

// Error is shaped for the one line of JSON on stderr:
// {"kind","error","status","details"}.
type Error struct {
	Kind    string         `json:"kind"`
	Message string         `json:"error"`
	Status  int            `json:"status,omitempty"`
	Details map[string]any `json:"details"`
}

func (e *Error) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if r := e.Reason(); r != "" {
		return e.Kind + ": " + r
	}
	return e.Kind
}

// Reason is details.reason, or "".
func (e *Error) Reason() string {
	if e.Details == nil {
		return ""
	}
	r, _ := e.Details["reason"].(string)
	return r
}

// ExitCode: 2 when the caller can fix the call or a guard refused it
// (nothing was sent), 1 otherwise.
func (e *Error) ExitCode() int {
	switch e.Kind {
	case Usage, Refused, InvalidName:
		return 2
	}
	return 1
}

// New builds an error of kind with an optional reason. The message is filled
// in by the CLI from the i18n catalog when left empty.
func New(kind, reason string) *Error {
	e := &Error{Kind: kind, Details: map[string]any{}}
	if reason != "" {
		e.Details["reason"] = reason
	}
	return e
}

// With adds a detail and returns e.
func (e *Error) With(key string, v any) *Error {
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	e.Details[key] = v
	return e
}

// Msg sets the message and returns e.
func (e *Error) Msg(format string, a ...any) *Error {
	e.Message = fmt.Sprintf(format, a...)
	return e
}

// Is reports whether err is an *Error of kind (and reason, when given).
func Is(err error, kind string, reason ...string) bool {
	var e *Error
	if !errors.As(err, &e) || e.Kind != kind {
		return false
	}
	return len(reason) == 0 || e.Reason() == reason[0]
}

// As returns err as *Error, or nil.
func As(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return nil
}

// Aborts reports whether a kind ends a multi-file call at once.
func Aborts(kind string) bool {
	return kind == Auth || kind == RateLimited || kind == ProxyRefused || kind == Connecting
}
