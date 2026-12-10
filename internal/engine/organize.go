package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/names"
)

// twin lists dir and reports an entry whose folded name equals name's but
// that is not self (the source of a rename).
func (a *Account) twin(ctx context.Context, p, self string) (string, error) {
	dir := names.Dir(p)
	cursor := ""
	for {
		es, next, err := a.Adapter.List(ctx, dir, cursor)
		if err != nil {
			if errs.Is(err, errs.NotFound) {
				return "", errs.New(errs.NoFolder, "")
			}
			return "", err
		}
		for _, e := range es {
			if e.Path == p && e.Path != self {
				return "", errs.New(errs.Exists, "").With("path", p)
			}
			if names.Fold(e.Path) == names.Fold(p) && e.Path != self {
				return e.Path, nil
			}
		}
		if next == "" {
			return "", nil
		}
		cursor = next
	}
}

// MkdirResult is the answer of mkdir.
type MkdirResult struct {
	Path    string   `json:"path"`
	Created []string `json:"created"`
	WebURL  string   `json:"web_url,omitempty"`
}

// Mkdir makes a folder, never over an existing one.
func (a *Account) Mkdir(ctx context.Context, arg string, parents bool) (*MkdirResult, error) {
	if a.Policy.ReadOnly {
		return nil, errs.New(errs.Refused, "read_only")
	}
	p, err := clean(arg)
	if err != nil {
		return nil, err
	}
	if p == "" {
		return nil, errs.New(errs.Exists, "")
	}
	if err := checkSegments(p); err != nil {
		return nil, err
	}
	release, err := a.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if _, err := a.reconcile(ctx); err != nil {
		return nil, err
	}
	res := &MkdirResult{Path: p}
	var chain []string
	if parents {
		segs := splitPath(p)
		for i := range segs {
			chain = append(chain, strings.Join(segs[:i+1], "/"))
		}
	} else {
		chain = []string{p}
	}
	for i, q := range chain {
		last := i == len(chain)-1
		if parents && !last {
			if e, err := a.Adapter.Stat(ctx, q); err == nil {
				if !e.IsDir() {
					return nil, errs.New(errs.Exists, "").With("path", q)
				}
				continue
			} else if !errs.Is(err, errs.NotFound) {
				return nil, err
			}
		}
		e, err := a.mkdirOne(ctx, q)
		if err != nil {
			if parents && last && errs.Is(err, errs.Exists) && len(res.Created) == 0 {
				// mkdir -p on an existing folder is fine, like the shell.
				if st, sErr := a.Adapter.Stat(ctx, q); sErr == nil && st.IsDir() {
					res.WebURL = st.WebURL
					return res, nil
				}
			}
			return nil, err
		}
		res.Created = append(res.Created, q)
		res.WebURL = e.WebURL
	}
	return res, nil
}

func (a *Account) mkdirOne(ctx context.Context, p string) (adapter.Entry, error) {
	if t, err := a.twin(ctx, p, ""); err != nil {
		return adapter.Entry{}, err
	} else if t != "" {
		return adapter.Entry{}, errs.New(errs.InvalidName, "collision").With("with", t)
	}
	op := adapter.Op{ID: copies.NewOpID(), Type: "mkdir", Path: p, Started: a.now()}
	if err := a.Store.Begin(op); err != nil {
		return adapter.Entry{}, err
	}
	e, err := a.Adapter.Mkdir(ctx, p)
	if err != nil {
		if kindOf(err) != errs.OutcomeUnknown {
			a.Store.End(op)
		}
		return adapter.Entry{}, err
	}
	a.Store.End(op)
	os.MkdirAll(a.Store.Local(p), 0o755)
	return e, nil
}

// MoveResult is the answer of mv.
type MoveResult struct {
	From   string `json:"from"`
	To     string `json:"to"`
	WebURL string `json:"web_url,omitempty"`
	// CopyMoved says the local copy moved along.
	CopyMoved bool `json:"copy_moved"`
}

// Move renames or moves a file inside one top-level folder. Folders come
// with v0.2.0.
func (a *Account) Move(ctx context.Context, srcArg, dstArg string, force bool) (*MoveResult, error) {
	if a.Policy.ReadOnly {
		return nil, errs.New(errs.Refused, "read_only")
	}
	if !a.Policy.AllowMove {
		return nil, errs.New(errs.Refused, "move_disabled")
	}
	src, err := clean(srcArg)
	if err != nil {
		return nil, err
	}
	dst, err := clean(dstArg)
	if err != nil {
		return nil, err
	}
	if strings.HasSuffix(dstArg, "/") || dst == "" {
		dst = names.Join(dst, names.Base(src))
	}
	if src == "" {
		return nil, errs.New(errs.Refused, "root")
	}
	if err := checkSegments(dst); err != nil {
		return nil, err
	}
	release, err := a.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if _, err := a.reconcile(ctx); err != nil {
		return nil, err
	}
	se, err := a.Adapter.Stat(ctx, src)
	if err != nil {
		if errs.Is(err, errs.NotFound) {
			return nil, errs.New(errs.Gone, "")
		}
		return nil, err
	}
	if se.Root {
		return nil, errs.New(errs.Refused, "root")
	}
	if se.IsDir() {
		return nil, errs.New(errs.Refused, "not_yet")
	}
	if se.Editing != "" {
		return nil, errs.New(errs.Locked, se.Editing)
	}
	parent, err := a.Adapter.Stat(ctx, names.Dir(dst))
	if err != nil {
		if errs.Is(err, errs.NotFound) {
			return nil, errs.New(errs.NoFolder, "")
		}
		return nil, err
	}
	if !parent.IsDir() {
		return nil, errs.New(errs.NoFolder, "")
	}
	if topOf(parent) != se.TopRoot {
		return nil, errs.New(errs.Refused, "cross_root")
	}
	if t, err := a.twin(ctx, dst, src); err != nil {
		return nil, err
	} else if t != "" {
		return nil, errs.New(errs.InvalidName, "collision").With("with", t)
	}
	rec, _, err := a.Store.Get(src)
	if err != nil {
		return nil, err
	}
	localSrc := a.Store.Local(src)
	_, hasLocal := os.Lstat(localSrc)
	if (rec != nil || hasLocal == nil) && !localFree(a.Store.Local(dst)) && !strings.EqualFold(src, dst) {
		return nil, errs.New(errs.Refused, "local_target_taken")
	}
	moving := se
	if rec != nil {
		// Only the item the copy was pulled from moves.
		if rec.Base.ID != "" && se.ID != rec.Base.ID {
			return nil, errs.New(errs.Gone, "")
		}
		moving.Version = rec.Base.Version
	} else {
		moving.Version = ""
	}
	op := adapter.Op{ID: copies.NewOpID(), Type: "move", Path: src, Dest: dst, Base: &se, Started: a.now()}
	if err := a.Store.Begin(op); err != nil {
		return nil, err
	}
	e, err := a.Adapter.Move(ctx, moving, dst)
	if err != nil {
		if kindOf(err) != errs.OutcomeUnknown {
			a.Store.End(op)
		}
		return nil, err
	}
	if err := a.moveLocal(src, dst, e); err != nil {
		return nil, err
	}
	a.Store.End(op)
	return &MoveResult{From: src, To: dst, WebURL: e.WebURL, CopyMoved: rec != nil}, nil
}

func topOf(folder adapter.Entry) string {
	if folder.TopRoot != "" {
		return folder.TopRoot
	}
	return ""
}

// moveLocal moves a copy and its record after the backend moved the item.
func (a *Account) moveLocal(src, dst string, e adapter.Entry) error {
	rec, _, err := a.Store.Get(src)
	if err != nil {
		return err
	}
	from, to := a.Store.Local(src), a.Store.Local(dst)
	if _, err := os.Lstat(from); err == nil {
		if err := mkdirFor(to); err != nil {
			return err
		}
		if err := os.Rename(from, to); err != nil {
			return errs.New(errs.LocalBusy, "pending_local_move")
		}
	}
	if rec == nil {
		return nil
	}
	if err := a.Store.Delete(src); err != nil {
		return err
	}
	rec.Path = dst
	// The move ran with a precondition on the copy's base, so the content
	// is what the copy was pulled from; the entry carries the new path.
	rec.Base = e
	return a.Store.Put(rec)
}

// DropReport is the answer of drop.
type DropReport struct {
	Results []Result `json:"results"`
}

// Drop removes unchanged copies and their state. It never removes a
// modified or new file and changes nothing in the backend.
func (a *Account) Drop(ctx context.Context, args []string) (*DropReport, error) {
	release, err := a.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	rep := &DropReport{}
	for _, arg := range args {
		p, err := clean(arg)
		if err != nil {
			return nil, err
		}
		ov, err := a.Store.Scan(p)
		if err != nil {
			return nil, err
		}
		if len(ov.Files) == 0 {
			rep.Results = append(rep.Results, Result{Path: p, Kind: errs.NotFound, Details: map[string]any{"local": true}})
			continue
		}
		for _, f := range ov.Files {
			switch f.State {
			case copies.StateClean:
				if err := os.Remove(a.Store.Local(f.Path)); err != nil && !os.IsNotExist(err) {
					rep.Results = append(rep.Results, Result{Path: f.Path, Kind: errs.LocalBusy, Reason: "open_file"})
					continue
				}
				a.Store.Delete(f.Path)
				rep.Results = append(rep.Results, Result{Path: f.Path, Result: "ok"})
			case copies.StateMissing:
				if _, renamed := ov.Renamed[f.Path]; renamed {
					rep.Results = append(rep.Results, Result{Path: f.Path, Kind: errs.Refused, Reason: "modified_copy"})
					continue
				}
				a.Store.Delete(f.Path)
				rep.Results = append(rep.Results, Result{Path: f.Path, Result: "ok"})
			default:
				rep.Results = append(rep.Results, Result{Path: f.Path, Kind: errs.Refused, Reason: "modified_copy", Details: map[string]any{"state": f.State}})
			}
		}
		start := a.Store.Local(p)
		if fi, err := os.Stat(start); err != nil || !fi.IsDir() {
			start = filepath.Dir(start)
		}
		removeEmptyDirs(start, a.Store.Root)
	}
	sortResults(rep.Results)
	return rep, nil
}

// removeEmptyDirs removes dir and empty parents up to (not including) root.
func removeEmptyDirs(dir, root string) {
	for dir != root && strings.HasPrefix(dir, root) {
		if os.Remove(dir) != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
