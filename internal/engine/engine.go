// Package engine runs the commands on one account: it ties the backend
// (adapter) to the local copies (copies.Store) and holds the rules that make
// files safe: never write without a precondition, never lose local work,
// never take a scratch file or a side file along.
package engine

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/lockfile"
	"github.com/wir-drei-digital/files/internal/names"
)

// Policy of an account.
type Policy struct {
	ReadOnly bool
	// AllowMove false disables mv.
	AllowMove bool
	// MaxCopiesBytes caps the bytes of all copies; 0 = no cap.
	MaxCopiesBytes int64
}

// Account is one configured account, ready to work.
type Account struct {
	Name    string
	Backend string
	Adapter adapter.Adapter
	Store   *copies.Store
	Policy  Policy
	// Lang picks the side file labels ("de": Ablage, meine).
	Lang string
	// Reserve is the free space pull leaves on the disk (default 1 GiB).
	Reserve int64
	// FreeBytes reports free space (test seam; nil = copies.FreeBytes).
	FreeBytes func(string) (int64, error)
	// Parallel is the number of concurrent downloads (default 4).
	Parallel int
	Now      func() time.Time
}

// Result is the outcome for one path in a multi-path call.
type Result struct {
	Path    string         `json:"path"`
	Result  string         `json:"result,omitempty"` // ok, unchanged, already_written, kept, skipped
	Kind    string         `json:"kind,omitempty"`
	Reason  string         `json:"reason,omitempty"`
	WebURL  string         `json:"web_url,omitempty"`
	Side    string         `json:"side,omitempty"`
	Details map[string]any `json:"details,omitempty"`
}

// Failed reports a result carrying an error kind.
func (r Result) Failed() bool { return r.Kind != "" }

func fail(p string, err error) Result {
	e := errs.As(err)
	if e == nil {
		e = errs.New(errs.Server, "unexpected").Msg("%v", err)
	}
	r := Result{Path: p, Kind: e.Kind, Reason: e.Reason()}
	if len(e.Details) > 0 {
		r.Details = map[string]any{}
		for k, v := range e.Details {
			if k != "reason" {
				r.Details[k] = v
			}
		}
		if len(r.Details) == 0 {
			r.Details = nil
		}
	}
	return r
}

func (a *Account) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Account) labels() (remote, mine string) {
	if a.Lang == "de" {
		return "Ablage", "meine"
	}
	return "remote", "mine"
}

// lock takes the account lock for the length of one command.
func (a *Account) lock(ctx context.Context) (func(), error) {
	release, err := lockfile.Acquire(ctx, a.Store.Meta("account.lock"), 30*time.Second, 15*time.Minute, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errs.New(errs.Busy, "copy_locked")
	}
	return release, nil
}

// clean turns an argument into a remote path or a usage error.
func clean(p string) (string, error) {
	c, ok := names.Clean(p)
	if !ok {
		return "", errs.New(errs.InvalidName, "encoding").With("path", p)
	}
	return c, nil
}

func checkSegments(p string) error {
	for _, seg := range splitPath(p) {
		if names.Reserved(seg) {
			return errs.New(errs.InvalidName, "reserved")
		}
	}
	return nil
}

func splitPath(p string) []string {
	if p == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			out = append(out, p[start:i])
			start = i + 1
		}
	}
	return append(out, p[start:])
}

// localFree checks that a local path is free (no file, no folder).
func localFree(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}

func mkdirFor(path string) error { return os.MkdirAll(filepath.Dir(path), 0o755) }
