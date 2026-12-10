package engine

import (
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/names"
)

// Connection is the remembered state of the account's connection, kept in
// .files/connection.json by the HTTP layer: a stop after 401, a lockout or
// throttle with its end.
type Connection struct {
	State string    `json:"state"` // connected, stopped, lockout, throttle, not_connected, connecting, reconnect_required
	Until time.Time `json:"until,omitempty"`
}

// LoadConnection reads the remembered state; a missing file is connected.
func LoadConnection(s *copies.Store, now time.Time) Connection {
	b, err := os.ReadFile(s.Meta("connection.json"))
	if err != nil {
		return Connection{State: "connected"}
	}
	var c Connection
	if json.Unmarshal(b, &c) != nil || c.State == "" {
		return Connection{State: "connected"}
	}
	if !c.Until.IsZero() && now.After(c.Until) {
		return Connection{State: "connected"}
	}
	return c
}

// SaveConnection remembers the state.
func SaveConnection(s *copies.Store, c Connection) error {
	if c.State == "connected" {
		err := os.Remove(s.Meta("connection.json"))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	b, _ := json.Marshal(c)
	return copies.WriteAtomic(s.Meta("connection.json"), s.Meta("tmp"), b)
}

// Status is the supervisor contract of `files status --local --json`, one per
// account: counts only, no paths.
type Status struct {
	Account      string `json:"account"`
	Backend      string `json:"backend"`
	Connection   string `json:"connection"`
	Modified     int    `json:"modified"`
	New          int    `json:"new"`
	Unknown      int    `json:"unknown"`
	Conflicts    int    `json:"conflicts"`
	OtherAccount int    `json:"other_account"`
	MovedLocally int    `json:"moved_locally"`
	InvalidNames int    `json:"invalid_names"`
	// Behind counts clean copies the backend has moved past; only without
	// --local.
	Behind *int `json:"behind,omitempty"`
	// Paths lists what is open, for humans; never in --local --json.
	Paths map[string][]string `json:"paths,omitempty"`
}

// Status counts the local picture; remote also asks the backend which
// clean copies are behind.
func (a *Account) Status(ctx context.Context, remote, withPaths bool) (*Status, error) {
	st := &Status{Account: a.Name, Backend: a.Backend, Connection: LoadConnection(a.Store, a.now()).State}
	ov, err := a.Store.Scan("")
	if err != nil {
		return nil, err
	}
	paths := map[string][]string{}
	renamedTo := map[string]bool{}
	for _, n := range ov.Renamed {
		renamedTo[n] = true
	}
	behind := 0
	st.InvalidNames = a.Store.LoadAccount().InvalidNames
	for _, f := range ov.Files {
		// A copy whose last push or pull ended with changed or gone stays a
		// conflict until the next success, without asking the storage.
		if f.Record != nil && f.Record.Conflict != "" && f.State != copies.StateOtherAccount {
			if f.State == copies.StateMissing {
				if _, renamed := ov.Renamed[f.Path]; !renamed {
					st.Conflicts++
					paths["conflicts"] = append(paths["conflicts"], f.Path)
					continue
				}
			} else if f.State != copies.StateClean {
				st.Conflicts++
				paths["conflicts"] = append(paths["conflicts"], f.Path)
				continue
			}
		}
		switch f.State {
		case copies.StateModified:
			st.Modified++
			if remote {
				if e, err := a.Adapter.Stat(ctx, f.Record.RemotePath()); err == nil && e.Version != f.Record.Base.Version {
					st.Conflicts++
					paths["conflicts"] = append(paths["conflicts"], f.Path)
					continue
				} else if err != nil && errs.Aborts(kindOf(err)) {
					return nil, err
				}
			}
			paths["modified"] = append(paths["modified"], f.Path)
		case copies.StateNew:
			if renamedTo[f.Path] {
				continue
			}
			st.New++
			paths["new"] = append(paths["new"], f.Path)
		case copies.StateUnknown:
			st.Unknown++
			paths["unknown"] = append(paths["unknown"], f.Path)
		case copies.StateOtherAccount:
			st.OtherAccount++
			paths["other_account"] = append(paths["other_account"], f.Path)
		case copies.StateMissing:
			if _, ok := ov.Renamed[f.Path]; ok {
				st.MovedLocally++
				paths["moved_locally"] = append(paths["moved_locally"], f.Path)
			}
		case copies.StateClean:
			if remote {
				e, err := a.Adapter.Stat(ctx, f.Record.RemotePath())
				if err != nil {
					if errs.Aborts(kindOf(err)) {
						return nil, err
					}
					continue
				}
				if e.Version != f.Record.Base.Version {
					behind++
					paths["behind"] = append(paths["behind"], f.Path)
				}
			}
		}
	}
	if remote {
		st.Behind = &behind
	}
	if withPaths {
		st.Paths = paths
	}
	return st, nil
}

// Info is the answer of info: the remote entry plus the copy.
type Info struct {
	adapter.Entry
	Copy      string     `json:"copy"`
	LocalPath string     `json:"local_path,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

// Info describes one path.
func (a *Account) Info(ctx context.Context, arg string) (*Info, error) {
	p, err := clean(arg)
	if err != nil {
		return nil, err
	}
	var e adapter.Entry
	if rec, _, _ := a.Store.Get(p); rec != nil {
		e, err = a.Adapter.Stat(ctx, rec.RemotePath())
	} else {
		e, err = a.resolve(ctx, p)
	}
	if err != nil {
		return nil, err
	}
	in := &Info{Entry: e, Copy: copies.StateNone}
	if e.IsDir() {
		return in, nil
	}
	fs, err := a.Store.Classify(p)
	if err != nil {
		return nil, err
	}
	in.Copy = fs.State
	if fs.Record != nil {
		t := fs.Record.CheckedAt
		in.CheckedAt = &t
		if fs.State == copies.StateClean && fs.Record.Base.Version != e.Version {
			in.Copy = "behind"
		}
		if fs.State == copies.StateModified && fs.Record.Base.Version != e.Version {
			in.Copy = "conflict"
		}
	}
	if fs.State != copies.StateNone {
		in.LocalPath = a.Store.Local(p)
	}
	return in, nil
}

// List is one level of a remote folder.
func (a *Account) List(ctx context.Context, arg string) ([]adapter.Entry, error) {
	p, err := clean(arg)
	if err != nil {
		return nil, err
	}
	dir := a.remotePath(ctx, p)
	var out []adapter.Entry
	cursor := ""
	for {
		es, next, err := a.Adapter.List(ctx, dir, cursor)
		if err != nil {
			return nil, err
		}
		out = append(out, es...)
		if next == "" {
			return out, nil
		}
		cursor = next
	}
}

// SearchLimit is the most hits search returns.
const SearchLimit = 50

// Search finds entries by name (and content, where the backend can).
func (a *Account) Search(ctx context.Context, text, in string, content bool) ([]adapter.Entry, bool, error) {
	if content && !a.Adapter.Capabilities().ContentSearch {
		return nil, false, errs.New(errs.Usage, "").Msg("this backend cannot search in content")
	}
	dir, err := clean(in)
	if err != nil {
		return nil, false, err
	}
	return a.Adapter.Search(ctx, adapter.Query{Text: text, In: dir, Content: content, Limit: SearchLimit})
}

// ListEntry is one item of ls: the remote entry plus, for a file with a
// copy, the copy's state and when it was last checked.
type ListEntry struct {
	adapter.Entry
	Copy      string     `json:"copy,omitempty"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

// ListWithCopies is List plus the local state of each file's copy.
func (a *Account) ListWithCopies(ctx context.Context, arg string) ([]ListEntry, error) {
	es, err := a.List(ctx, arg)
	if err != nil {
		return nil, err
	}
	out := make([]ListEntry, 0, len(es))
	for _, e := range es {
		le := ListEntry{Entry: e}
		if !e.IsDir() {
			if st, err := a.Store.Classify(names.NFC(e.Path)); err == nil && st.Record != nil && st.State != copies.StateUnknown {
				le.Copy = st.State
				if st.State == copies.StateClean && st.Record.Base.Version != e.Version {
					le.Copy = "behind"
				}
				if st.State == copies.StateModified && st.Record.Base.Version != e.Version {
					le.Copy = "conflict"
				}
				t := st.Record.CheckedAt
				le.CheckedAt = &t
			}
		}
		out = append(out, le)
	}
	return out, nil
}
