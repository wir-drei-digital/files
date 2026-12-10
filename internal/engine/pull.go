package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/names"
)

// PullMode chooses what pull does when the remote and the copy both changed.
type PullMode struct {
	// Side writes the remote version next to the copy and makes it the
	// copy's new base, so the agent can merge and push.
	Side bool
	// Theirs makes the remote version the copy and puts the local one next
	// to it as "<name> (mine)".
	Theirs bool
	// DryRun only counts.
	DryRun bool
}

// PullReport is the answer of pull.
type PullReport struct {
	Results []Result `json:"results"`
	// Files and Bytes count what was (or, with --dry-run, would be) loaded.
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// Root is the local folder of the account's copies.
	Root   string `json:"root"`
	DryRun bool   `json:"dry_run,omitempty"`
}

type pullJob struct {
	// path is the copy's NFC path; entry.Path is the storage's spelling.
	path  string
	entry adapter.Entry
	state copies.FileState
	// replaces is the local size this download replaces (budget).
	replaces int64
	side     bool
	theirs   bool
}

// Pull fetches files and folders as copies.
func (a *Account) Pull(ctx context.Context, args []string, mode PullMode) (*PullReport, error) {
	if mode.Side && mode.Theirs {
		return nil, errs.New(errs.Usage, "").Msg("--side and --theirs exclude each other")
	}
	release, err := a.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	a.Store.CleanTmp()
	if _, err := a.reconcile(ctx); err != nil {
		return nil, err
	}
	rep := &PullReport{Root: a.Store.Root, DryRun: mode.DryRun}
	var jobs []pullJob
	for _, arg := range args {
		p, err := clean(arg)
		if err != nil {
			return nil, err
		}
		e, err := a.resolve(ctx, p)
		if err != nil {
			if errs.Aborts(kindOf(err)) {
				return nil, err
			}
			rep.Results = append(rep.Results, fail(p, err))
			continue
		}
		var entries []adapter.Entry
		if e.IsDir() {
			entries, err = a.listTree(ctx, p)
			if err != nil {
				if errs.Aborts(kindOf(err)) {
					return nil, err
				}
				rep.Results = append(rep.Results, fail(p, err))
				continue
			}
		} else {
			entries = []adapter.Entry{e}
		}
		js, rs, err := a.planPull(entries, mode)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, js...)
		rep.Results = append(rep.Results, rs...)
	}
	for _, j := range jobs {
		rep.Files++
		rep.Bytes += j.entry.Size
	}
	if !mode.DryRun {
		if err := a.rememberInvalid(rep.Results); err != nil {
			return nil, err
		}
	}
	if mode.DryRun || len(jobs) == 0 {
		sortResults(rep.Results)
		return rep, nil
	}
	if err := a.checkRoom(jobs); err != nil {
		return nil, err
	}
	rs, err := a.runPull(ctx, jobs)
	rep.Results = append(rep.Results, rs...)
	sortResults(rep.Results)
	return rep, err
}

func kindOf(err error) string {
	if e := errs.As(err); e != nil {
		return e.Kind
	}
	return ""
}

func sortResults(rs []Result) {
	sort.SliceStable(rs, func(i, j int) bool { return rs[i].Path < rs[j].Path })
}

// listTree lists every file under dir, depth first.
func (a *Account) listTree(ctx context.Context, dir string) ([]adapter.Entry, error) {
	var out []adapter.Entry
	queue := []string{dir}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		cursor := ""
		for {
			es, next, err := a.Adapter.List(ctx, d, cursor)
			if err != nil {
				return nil, err
			}
			for _, e := range es {
				if e.IsDir() {
					queue = append(queue, e.Path)
				} else {
					out = append(out, e)
				}
			}
			if next == "" {
				break
			}
			cursor = next
		}
	}
	return out, nil
}

// planPull decides per entry: skip, fetch, or report.
func (a *Account) planPull(entries []adapter.Entry, mode PullMode) ([]pullJob, []Result, error) {
	var jobs []pullJob
	var results []Result
	// Names that fall together locally: keep the one with a copy, else the
	// first by bytes; report the others.
	byFold := map[string][]adapter.Entry{}
	for _, e := range entries {
		k := names.Fold(e.Path)
		byFold[k] = append(byFold[k], e)
	}
	var keep []adapter.Entry
	for _, group := range byFold {
		sort.Slice(group, func(i, j int) bool { return group[i].Path < group[j].Path })
		chosen := 0
		if len(group) > 1 {
			for i, e := range group {
				if rec, _, _ := a.Store.Get(names.NFC(e.Path)); rec != nil && rec.RemotePath() == e.Path {
					chosen = i
					break
				}
			}
			var all []string
			for _, e := range group {
				all = append(all, e.Path)
			}
			for i, e := range group {
				if i != chosen {
					results = append(results, Result{Path: e.Path, Kind: errs.InvalidName, Reason: "collision", Details: map[string]any{"with": all}})
				}
			}
		}
		keep = append(keep, group[chosen])
	}
	for _, e := range keep {
		lp := names.NFC(e.Path)
		if err := a.checkLocal(lp); err != nil {
			results = append(results, fail(lp, err))
			continue
		}
		if a.pending[lp] {
			results = append(results, Result{Path: lp, Kind: errs.OutcomeUnknown})
			continue
		}
		st, err := a.Store.Classify(lp)
		if err != nil {
			return nil, nil, err
		}
		job := pullJob{path: lp, entry: e, state: st}
		switch st.State {
		case copies.StateUnknown:
			results = append(results, Result{Path: lp, Kind: errs.InvalidName, Reason: "collision"})
			continue
		case copies.StateOtherAccount:
			results = append(results, Result{Path: lp, Kind: errs.Refused, Reason: "other_account"})
			continue
		case copies.StateNone, copies.StateMissing:
		case copies.StateClean:
			if st.Record.Base.Version == e.Version {
				st.Record.CheckedAt = a.now()
				if err := a.Store.Put(st.Record); err != nil {
					return nil, nil, err
				}
				results = append(results, Result{Path: lp, Result: "unchanged", WebURL: e.WebURL})
				continue
			}
			job.replaces = st.Size
		case copies.StateModified:
			if st.Record.Base.Version == e.Version {
				st.Record.CheckedAt = a.now()
				if err := a.Store.Put(st.Record); err != nil {
					return nil, nil, err
				}
				results = append(results, Result{Path: lp, Result: "kept", State: copies.StateModified, WebURL: e.WebURL})
				continue
			}
			switch {
			case mode.Side:
				job.side = true
			case mode.Theirs:
				job.theirs = true
			default:
				if err := a.markConflict(st.Record, errs.Changed); err != nil {
					return nil, nil, err
				}
				results = append(results, Result{Path: lp, Kind: errs.Changed, WebURL: e.WebURL})
				continue
			}
		case copies.StateNew:
			// A local file nobody pulled sits where the remote one would go.
			if !mode.Theirs {
				results = append(results, Result{Path: lp, Kind: errs.Exists, WebURL: e.WebURL})
				continue
			}
			job.theirs = true
		}
		jobs = append(jobs, job)
	}
	return jobs, results, nil
}

// checkRoom enforces the copies budget and the free space reserve.
func (a *Account) checkRoom(jobs []pullJob) error {
	var incoming, replaced int64
	for _, j := range jobs {
		incoming += j.entry.Size
		if !j.side && !j.theirs {
			replaced += j.replaces
		}
	}
	if max := a.Policy.MaxCopiesBytes; max > 0 {
		have, err := a.Store.CopiesBytes()
		if err != nil {
			return err
		}
		free := max - have
		if free < 0 {
			free = 0
		}
		if incoming-replaced > free {
			return errs.New(errs.Refused, "copies_budget").With("needed_bytes", incoming-replaced).With("free_budget_bytes", free)
		}
	}
	freeFn := a.FreeBytes
	if freeFn == nil {
		freeFn = copies.FreeBytes
	}
	reserve := a.Reserve
	if reserve == 0 {
		reserve = 1 << 30
	}
	if avail, err := freeFn(a.Store.Root); err == nil && incoming+reserve > avail {
		return errs.New(errs.NoLocalRoom, "").With("needed_bytes", incoming).With("available_bytes", avail)
	}
	return nil
}

func (a *Account) runPull(ctx context.Context, jobs []pullJob) ([]Result, error) {
	par := a.Parallel
	if par <= 0 {
		par = 4
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu      sync.Mutex
		results []Result
		abort   error
		wg      sync.WaitGroup
		sem     = make(chan struct{}, par)
	)
	for _, j := range jobs {
		wg.Add(1)
		sem <- struct{}{}
		go func(j pullJob) {
			defer wg.Done()
			defer func() { <-sem }()
			r, err := a.fetch(ctx, j)
			mu.Lock()
			defer mu.Unlock()
			if err != nil && errs.Aborts(kindOf(err)) {
				if abort == nil {
					abort = err
				}
				cancel()
				return
			}
			if err != nil {
				r = fail(j.entry.Path, err)
			}
			results = append(results, r)
		}(j)
	}
	wg.Wait()
	return results, abort
}

// fetch downloads one file into .files/tmp, checks it, and places it. Right
// before placing it looks at the local file again (by hash): if it changed
// since the plan, the download is discarded. A file that must not exist is
// placed exclusively, never with a plain rename.
func (a *Account) fetch(ctx context.Context, j pullJob) (Result, error) {
	p := j.path
	remoteLabel, mineLabel := a.labels()
	tmp, err := os.CreateTemp(a.Store.Meta("tmp"), "pull-*")
	if err != nil {
		return Result{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha256.New()
	e, err := a.Adapter.Download(ctx, j.entry.Path, io.MultiWriter(tmp, h))
	if err != nil {
		tmp.Close()
		return Result{}, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return Result{}, roomErr(err)
	}
	if err := tmp.Close(); err != nil {
		return Result{}, roomErr(err)
	}
	fi, err := os.Stat(tmpName)
	if err != nil {
		return Result{}, err
	}
	if fi.Size() != e.Size {
		return Result{}, errs.New(errs.Busy, "version_unstable")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	res := Result{Path: p, Result: "ok", WebURL: e.WebURL}
	if e.Path != p {
		res.RemotePath = e.Path
	}
	if err := a.stillHeld(); err != nil {
		return Result{}, err
	}
	now, err := a.Store.ClassifyStrict(p)
	if err != nil {
		return Result{}, err
	}
	target := a.Store.Local(p)
	if err := mkdirFor(target); err != nil {
		return Result{}, roomErr(err)
	}
	rec := &copies.Record{Path: p, Base: e, SHA256: sum, Size: e.Size, PulledAt: a.now(), CheckedAt: a.now()}
	if e.Path != p {
		rec.Remote = e.Path
	}
	switch {
	case j.side:
		if now.State != copies.StateModified {
			return a.discarded(j, now)
		}
		side := names.Side(p, remoteLabel)
		if err := placeErr(copies.Place(tmpName, a.Store.Local(side)), side); err != nil {
			return Result{}, err
		}
		res.Side = side
		// The copy keeps the agent's bytes; the record describes the
		// storage's version, so the copy reads as modified until merged.
		rec.SideSHA256 = sum
	case j.theirs:
		if now.State != j.state.State || (j.state.SHA256 != "" && now.SHA256 != j.state.SHA256) {
			return a.discarded(j, now)
		}
		mine := names.Side(p, mineLabel)
		if err := placeErr(copies.Place(target, a.Store.Local(mine)), mine); err != nil {
			return Result{}, err
		}
		res.Side = mine
		if err := placeErr(copies.Place(tmpName, target), p); err != nil {
			return Result{}, err
		}
		rec.MTime = mtime(target)
	case j.state.State == copies.StateClean:
		if now.State != copies.StateClean {
			return a.discarded(j, now)
		}
		if err := os.Rename(tmpName, target); err != nil {
			return Result{}, errs.New(errs.LocalBusy, "open_file")
		}
		rec.MTime = mtime(target)
	default: // none or missing: the name must still be free
		if err := copies.Place(tmpName, target); err != nil {
			if err == copies.ErrTaken {
				return Result{Path: p, Kind: errs.Exists, WebURL: e.WebURL}, nil
			}
			return Result{}, roomErr(err)
		}
		rec.MTime = mtime(target)
	}
	if err := a.Store.Put(rec); err != nil {
		return Result{}, err
	}
	return res, nil
}

// discarded reports a download thrown away because the local file changed
// while it loaded.
func (a *Account) discarded(j pullJob, now copies.FileState) (Result, error) {
	if now.State == copies.StateModified && now.Record != nil {
		if err := a.markConflict(now.Record, errs.Changed); err != nil {
			return Result{}, err
		}
		return Result{Path: j.path, Kind: errs.Changed, WebURL: j.entry.WebURL}, nil
	}
	return Result{Path: j.path, Kind: errs.Exists, WebURL: j.entry.WebURL}, nil
}

func placeErr(err error, p string) error {
	if err == nil {
		return nil
	}
	if err == copies.ErrTaken {
		return errs.New(errs.Refused, "local_target_taken").With("local_path", p)
	}
	return roomErr(err)
}

func mtime(path string) time.Time {
	if fi, err := os.Stat(path); err == nil {
		return fi.ModTime()
	}
	return time.Time{}
}

// markConflict remembers on the record that its last push or pull ended
// with kind (changed, gone), so status counts it without the network.
func (a *Account) markConflict(rec *copies.Record, kind string) error {
	if rec == nil || rec.Conflict == kind {
		return nil
	}
	rec.Conflict = kind
	return a.Store.Put(rec)
}

// rememberInvalid stores how many remote names this pull could not fetch.
func (a *Account) rememberInvalid(rs []Result) error {
	n := 0
	for _, r := range rs {
		if r.Kind == errs.InvalidName {
			n++
		}
	}
	st := a.Store.LoadAccount()
	if st.InvalidNames == n {
		return nil
	}
	st.InvalidNames = n
	return a.Store.SaveAccount(st)
}

func roomErr(err error) error {
	if isNoSpace(err) {
		return errs.New(errs.NoLocalRoom, "")
	}
	return err
}
