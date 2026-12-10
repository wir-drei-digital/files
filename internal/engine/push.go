package engine

import (
	"context"
	"errors"
	"io"
	"os"
	"syscall"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/names"
)

func isNoSpace(err error) bool { return errors.Is(err, syscall.ENOSPC) }

// PushReport is the answer of push.
type PushReport struct {
	Results []Result `json:"results"`
	// SkippedNew counts new files in a pushed folder that were not named
	// and not covered by --new.
	SkippedNew int `json:"skipped_new"`
}

type pushTarget struct {
	path     string
	explicit bool
}

// Push writes modified copies back, each only while the remote is still at
// the copy's base. New files go out only when named or with newFiles.
func (a *Account) Push(ctx context.Context, args []string, newFiles bool) (*PushReport, error) {
	if a.Policy.ReadOnly {
		return nil, errs.New(errs.Refused, "read_only")
	}
	release, err := a.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	a.Store.CleanTmp()
	written, err := a.reconcile(ctx)
	if err != nil {
		return nil, err
	}
	rep := &PushReport{}
	var targets []pushTarget
	ov, err := a.Store.Scan("")
	if err != nil {
		return nil, err
	}
	for _, arg := range args {
		p, err := clean(arg)
		if err != nil {
			return nil, err
		}
		fi, statErr := os.Stat(a.Store.Local(p))
		switch {
		case statErr == nil && fi.IsDir():
			paths, err := a.Store.Walk(p)
			if err != nil {
				return nil, err
			}
			for _, q := range paths {
				if hiddenBelow(q, p) {
					continue
				}
				targets = append(targets, pushTarget{path: q})
			}
		case statErr == nil:
			targets = append(targets, pushTarget{path: p, explicit: true})
		default:
			if n, ok := ov.Renamed[p]; ok {
				rep.Results = append(rep.Results, Result{Path: p, Kind: errs.Refused, Reason: "local_rename", Details: map[string]any{"local_path": n}})
				continue
			}
			rep.Results = append(rep.Results, Result{Path: p, Kind: errs.NotFound, Details: map[string]any{"local": true}})
		}
	}
	for _, t := range targets {
		if w, ok := written[t.path]; ok {
			rep.Results = append(rep.Results, Result{Path: t.path, Result: "already_written", WebURL: w.WebURL})
			continue
		}
		r, skippedNew, err := a.pushOne(ctx, t, newFiles, ov)
		if err != nil {
			return rep, err
		}
		if skippedNew {
			rep.SkippedNew++
			continue
		}
		if r.Path != "" {
			rep.Results = append(rep.Results, r)
		}
	}
	// Results of reconciled writes that were not among the targets.
	for p, e := range written {
		found := false
		for _, r := range rep.Results {
			if r.Path == p {
				found = true
			}
		}
		if !found {
			rep.Results = append(rep.Results, Result{Path: p, Result: "already_written", WebURL: e.WebURL})
		}
	}
	sortResults(rep.Results)
	return rep, nil
}

// hiddenBelow reports a dot segment in q below dir: such files go out only
// when named.
func hiddenBelow(q, dir string) bool {
	rest := q
	if dir != "" {
		rest = q[len(dir)+1:]
	}
	for _, seg := range splitPath(rest) {
		if names.Hidden(seg) {
			return true
		}
	}
	return false
}

func (a *Account) pushOne(ctx context.Context, t pushTarget, newFiles bool, ov *copies.Overview) (Result, bool, error) {
	p := t.path
	base := names.Base(p)
	if names.Scratch(base) {
		if t.explicit {
			return Result{Path: p, Result: "skipped", Reason: "scratch"}, false, nil
		}
		return Result{}, false, nil
	}
	if names.IsSide(p) {
		if t.explicit {
			return Result{Path: p, Kind: errs.Refused, Reason: "side_copy"}, false, nil
		}
		return Result{}, false, nil
	}
	st, err := a.Store.Classify(p)
	if err != nil {
		return Result{}, false, err
	}
	switch st.State {
	case copies.StateClean:
		return Result{Path: p, Result: "unchanged", WebURL: st.Record.Base.WebURL}, false, nil
	case copies.StateUnknown:
		return Result{Path: p, Kind: errs.InvalidName, Reason: "collision"}, false, nil
	case copies.StateOtherAccount:
		return Result{Path: p, Kind: errs.Refused, Reason: "other_account"}, false, nil
	case copies.StateNew:
		if old, ok := ov.RenamedFrom(p); ok {
			return Result{Path: p, Kind: errs.Refused, Reason: "local_rename", Details: map[string]any{"copy_of": old}}, false, nil
		}
		if !t.explicit && !newFiles {
			return Result{}, true, nil
		}
		if err := checkSegments(p); err != nil {
			return fail(p, err), false, nil
		}
		r, err := a.write(ctx, p, nil)
		return r, false, abortOnly(err)
	case copies.StateModified:
		r, err := a.write(ctx, p, st.Record)
		return r, false, abortOnly(err)
	}
	return Result{Path: p, Result: "unchanged"}, false, nil
}

// abortOnly passes on only the errors that end the whole call.
func abortOnly(err error) error {
	if err != nil && errs.Aborts(kindOf(err)) {
		return err
	}
	return nil
}

// fileBody is a Body over a snapshot file.
type fileBody struct {
	*os.File
	size int64
}

func (b fileBody) Size() int64 { return b.size }

// write uploads a snapshot of the local file: Replace against rec.Base, or
// Create when rec is nil. Errors become the result; only aborting errors
// are also returned.
func (a *Account) write(ctx context.Context, p string, rec *copies.Record) (Result, error) {
	snap, sum, size, err := a.snapshot(p)
	if err != nil {
		return fail(p, err), nil
	}
	defer func() { snap.Close(); os.Remove(snap.Name()) }()
	if max := a.Adapter.Capabilities().MaxSingleUpload; max > 0 && size > max && !a.Adapter.Capabilities().Chunked {
		return Result{Path: p, Kind: errs.Refused, Reason: "too_large"}, nil
	}
	op := adapter.Op{ID: copies.NewOpID(), Type: "create", Path: p, Size: size, SHA256: sum, Started: a.now()}
	if rec != nil {
		op.Type = "replace"
		b := rec.Base
		op.Base = &b
	}
	if err := a.Store.Begin(op); err != nil {
		return fail(p, err), nil
	}
	body := fileBody{snap, size}
	var e adapter.Entry
	if rec != nil {
		e, err = a.Adapter.Replace(ctx, p, rec.Base, body)
	} else {
		e, err = a.Adapter.Create(ctx, p, body)
	}
	if err != nil {
		if kindOf(err) != errs.OutcomeUnknown {
			a.Store.End(op)
		}
		r := fail(p, err)
		r.WebURL = ""
		if rec != nil {
			r.WebURL = rec.Base.WebURL
		}
		return r, err
	}
	if err := a.settle(p, e, sum, size); err != nil {
		return fail(p, err), nil
	}
	a.Store.End(op)
	return Result{Path: p, Result: "ok", WebURL: e.WebURL}, nil
}

// settle records that the remote now holds the bytes with sum.
func (a *Account) settle(p string, e adapter.Entry, sum string, size int64) error {
	rec := &copies.Record{Path: p, Base: e, SHA256: sum, Size: size, PulledAt: a.now(), CheckedAt: a.now()}
	// Keep the mtime shortcut only when the file still holds what went out.
	if cur, n, err := copies.Hash(a.Store.Local(p)); err == nil && cur == sum && n == size {
		if fi, err := os.Stat(a.Store.Local(p)); err == nil {
			rec.MTime = fi.ModTime()
		}
	}
	return a.Store.Put(rec)
}

// snapshot copies the local file into .files/tmp so the upload sends one
// stable version even while an editor keeps saving.
func (a *Account) snapshot(p string) (*os.File, string, int64, error) {
	src, err := os.Open(a.Store.Local(p))
	if err != nil {
		return nil, "", 0, errs.New(errs.LocalBusy, "open_file")
	}
	defer src.Close()
	dst, err := os.CreateTemp(a.Store.Meta("tmp"), "push-*")
	if err != nil {
		return nil, "", 0, err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(dst.Name())
		return nil, "", 0, roomErr(err)
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		os.Remove(dst.Name())
		return nil, "", 0, roomErr(err)
	}
	sum, size, err := copies.Hash(dst.Name())
	if err != nil {
		dst.Close()
		os.Remove(dst.Name())
		return nil, "", 0, err
	}
	return dst, sum, size, nil
}

// reconcile clears up writes and moves that got no reply. It returns the
// paths whose write turned out to have arrived.
func (a *Account) reconcile(ctx context.Context) (map[string]adapter.Entry, error) {
	ops, err := a.Store.Pending()
	if err != nil {
		return nil, err
	}
	written := map[string]adapter.Entry{}
	for _, op := range ops {
		outcome, e, err := a.Adapter.Reconcile(ctx, op)
		if err != nil {
			if errs.Aborts(kindOf(err)) {
				return nil, err
			}
			continue // try again next time
		}
		if outcome == adapter.Arrived {
			switch op.Type {
			case "create", "replace":
				if err := a.settle(op.Path, e, op.SHA256, op.Size); err != nil {
					return nil, err
				}
				written[op.Path] = e
			case "move":
				if err := a.moveLocal(op.Path, op.Dest, e); err != nil {
					return nil, err
				}
			}
		} else {
			if err := a.Adapter.Abandon(ctx, op); err != nil {
				continue
			}
		}
		if err := a.Store.End(op); err != nil {
			return nil, err
		}
	}
	return written, nil
}
