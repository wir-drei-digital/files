// Package engine runs the commands on one account: it ties the backend
// (adapter) to the local copies (copies.Store) and holds the rules that make
// files safe: never write without a precondition, never lose local work,
// never take a scratch file or a side file along.
package engine

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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
	// Proxy is set in proxy mode: a newer connection revision lifts a stop.
	Proxy bool
	// Unconnected marks an account the person has not connected: it has no
	// Adapter and only its copies can be looked at.
	Unconnected bool

	held *lockfile.Lock
	// pending holds paths whose journalled op is not cleared up yet: every
	// command on them ends with outcome_unknown.
	pending map[string]bool
}

// Result is the outcome for one path in a multi-path call.
type Result struct {
	Path   string `json:"path"`
	Result string `json:"result,omitempty"` // ok, unchanged, already_written, kept, skipped
	Kind   string `json:"kind,omitempty"`
	Reason string `json:"reason,omitempty"`
	WebURL string `json:"web_url,omitempty"`
	Side   string `json:"side,omitempty"`
	// State qualifies a result: kept carries "modified".
	State string `json:"state,omitempty"`
	// RemotePath is the storage's spelling where it differs from Path.
	RemotePath string         `json:"remote_path,omitempty"`
	Details    map[string]any `json:"details,omitempty"`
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

// Lock timings: the holder touches the lock every lockBeat; a lock untouched
// for lockStale counts as abandoned.
var (
	lockWait  = 30 * time.Second
	lockStale = 5 * time.Minute
	lockBeat  = 30 * time.Second
)

// lock takes the account lock for the length of one command.
func (a *Account) lock(ctx context.Context) (func(), error) {
	l, err := lockfile.Hold(ctx, a.Store.Meta("account.lock"), lockWait, lockStale, lockBeat)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errs.New(errs.Busy, "copy_locked")
	}
	a.held = l
	return func() { a.held = nil; l.Release() }, nil
}

// stillHeld is checked before every local placement and every remote write:
// a holder suspended past lockStale may have lost the lock to a takeover.
func (a *Account) stillHeld() error {
	if a.held != nil && !a.held.Held() {
		return errs.New(errs.Busy, "copy_locked")
	}
	return nil
}

// clean turns an argument into a remote path or a usage error.
func clean(p string) (string, error) {
	c, ok := names.Clean(p)
	if !ok {
		return "", errs.New(errs.InvalidName, "encoding").With("path", p)
	}
	return c, nil
}

// checkSegments checks a name files creates in the storage: it must be usable
// from every system, so the Windows rules apply everywhere.
func checkSegments(p string) error {
	for _, seg := range splitPath(p) {
		if names.Unsafe(seg) {
			return errs.New(errs.InvalidName, "encoding")
		}
		if names.Reserved(seg) {
			return errs.New(errs.InvalidName, "reserved")
		}
	}
	return nil
}

// windowsMaxPath is the longest local path Windows takes without the long
// path setting.
const windowsMaxPath = 259

// checkLocal checks a remote name before it becomes a local file: it must
// stay inside the copies root everywhere, and obey the Windows rules only on
// Windows.
func (a *Account) checkLocal(p string) error {
	for _, seg := range splitPath(p) {
		if names.Unsafe(seg) {
			return errs.New(errs.InvalidName, "encoding")
		}
		if runtime.GOOS == "windows" && names.Reserved(seg) {
			return errs.New(errs.InvalidName, "reserved")
		}
	}
	if runtime.GOOS == "windows" && len(a.Store.Local(p)) > windowsMaxPath {
		return errs.New(errs.InvalidName, "reserved").With("too_long", true)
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

// resolve finds the entry for an NFC path. Where the storage spells a name
// differently (an NFD name written by a Mac client), it walks the path
// segment by segment, listing each parent and comparing NFC.
func (a *Account) resolve(ctx context.Context, p string) (adapter.Entry, error) {
	e, err := a.Adapter.Stat(ctx, p)
	if err == nil || !errs.Is(err, errs.NotFound) || p == "" {
		return e, err
	}
	notFound := err
	cur := ""
	var found adapter.Entry
	for _, seg := range splitPath(p) {
		match := false
		cursor := ""
		for !match {
			es, next, lErr := a.Adapter.List(ctx, cur, cursor)
			if lErr != nil {
				if errs.Is(lErr, errs.NotFound) {
					return adapter.Entry{}, notFound
				}
				return adapter.Entry{}, lErr
			}
			for _, c := range es {
				if names.NFC(names.Base(c.Path)) == seg {
					found, match = c, true
					break
				}
			}
			if next == "" {
				break
			}
			cursor = next
		}
		if !match {
			return adapter.Entry{}, notFound
		}
		cur = found.Path
	}
	return found, nil
}

// remotePath returns the storage's spelling of an NFC path: the recorded one
// for a copy, else the resolved one, else p itself.
func (a *Account) remotePath(ctx context.Context, p string) string {
	if rec, _, _ := a.Store.Get(p); rec != nil {
		return rec.RemotePath()
	}
	if e, err := a.resolve(ctx, p); err == nil {
		return e.Path
	}
	return p
}
