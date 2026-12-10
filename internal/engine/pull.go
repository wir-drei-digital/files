package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"sort"
	"sync"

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
		e, err := a.Adapter.Stat(ctx, p)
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
				if rec, _, _ := a.Store.Get(e.Path); rec != nil {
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
		if e.Path != names.NFC(e.Path) {
			results = append(results, Result{Path: e.Path, Kind: errs.InvalidName, Reason: "encoding"})
			continue
		}
		if err := checkSegments(e.Path); err != nil {
			results = append(results, fail(e.Path, err))
			continue
		}
		st, err := a.Store.Classify(e.Path)
		if err != nil {
			return nil, nil, err
		}
		job := pullJob{entry: e, state: st}
		switch st.State {
		case copies.StateUnknown:
			results = append(results, Result{Path: e.Path, Kind: errs.InvalidName, Reason: "collision"})
			continue
		case copies.StateOtherAccount:
			results = append(results, Result{Path: e.Path, Kind: errs.Refused, Reason: "other_account"})
			continue
		case copies.StateNone, copies.StateMissing:
		case copies.StateClean:
			if st.Record.Base.Version == e.Version {
				st.Record.CheckedAt = a.now()
				if err := a.Store.Put(st.Record); err != nil {
					return nil, nil, err
				}
				results = append(results, Result{Path: e.Path, Result: "unchanged", WebURL: e.WebURL})
				continue
			}
			job.replaces = st.Size
		case copies.StateModified:
			if st.Record.Base.Version == e.Version {
				st.Record.CheckedAt = a.now()
				if err := a.Store.Put(st.Record); err != nil {
					return nil, nil, err
				}
				results = append(results, Result{Path: e.Path, Result: "kept", Reason: "modified", WebURL: e.WebURL})
				continue
			}
			switch {
			case mode.Side:
				job.side = true
			case mode.Theirs:
				job.theirs = true
			default:
				results = append(results, Result{Path: e.Path, Kind: errs.Changed, WebURL: e.WebURL})
				continue
			}
		case copies.StateNew:
			// A local file nobody pulled sits where the remote one would go.
			if !mode.Theirs {
				results = append(results, Result{Path: e.Path, Kind: errs.Exists, WebURL: e.WebURL})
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

// fetch downloads one file into .files/tmp, checks it, and puts it in place.
func (a *Account) fetch(ctx context.Context, j pullJob) (Result, error) {
	p := j.entry.Path
	remoteLabel, mineLabel := a.labels()
	tmp, err := os.CreateTemp(a.Store.Meta("tmp"), "pull-*")
	if err != nil {
		return Result{}, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	h := sha256.New()
	e, err := a.Adapter.Download(ctx, p, io.MultiWriter(tmp, h))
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
	target := a.Store.Local(p)
	switch {
	case j.side:
		side := names.Side(p, remoteLabel)
		target = a.Store.Local(side)
		res.Side = side
	case j.theirs:
		mine := names.Side(p, mineLabel)
		if !localFree(a.Store.Local(mine)) {
			return Result{}, errs.New(errs.Refused, "local_target_taken").With("local_path", mine)
		}
		if err := os.Rename(a.Store.Local(p), a.Store.Local(mine)); err != nil {
			return Result{}, errs.New(errs.LocalBusy, "open_file")
		}
		res.Side = mine
	}
	if err := mkdirFor(target); err != nil {
		return Result{}, roomErr(err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		return Result{}, errs.New(errs.LocalBusy, "open_file")
	}
	rec := &copies.Record{Path: p, Base: e, SHA256: sum, Size: e.Size, PulledAt: a.now(), CheckedAt: a.now()}
	if !j.side {
		if fi, err := os.Stat(target); err == nil {
			rec.MTime = fi.ModTime()
		}
	} else if j.state.Record != nil {
		// The copy keeps the agent's bytes; its base is now the remote
		// version, so the next push overwrites only what the agent merged.
		rec.MTime = j.state.Record.MTime
	}
	if err := a.Store.Put(rec); err != nil {
		return Result{}, err
	}
	return res, nil
}

func roomErr(err error) error {
	if isNoSpace(err) {
		return errs.New(errs.NoLocalRoom, "")
	}
	return err
}
