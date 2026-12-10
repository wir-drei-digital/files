// Package fake is an in-memory backend for tests. It behaves like the
// strictest real backend we know: names are case sensitive (Nextcloud),
// every write bumps the version, and it can be told to act like a human
// (change, rename, lock a file) or to lose a reply.
package fake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/names"
)

type item struct {
	id       string
	folder   bool
	data     []byte
	version  int
	modified time.Time
	by       string
	editing  string
	readOnly bool
	root     bool
}

// Fake is safe for concurrent use.
type Fake struct {
	mu     sync.Mutex
	items  map[string]*item // exact path -> item; "" is the root
	nextID int
	now    func() time.Time

	// Requests counts calls per method name.
	Requests map[string]int
	// BeforeDownloadReturns runs after the bytes are read and before
	// Download returns, without the lock: a human saving mid-download.
	BeforeDownloadReturns func(path string)
	// LoseNextReply makes the next write take effect and then fail with
	// outcome_unknown, as if the connection dropped before the reply.
	LoseNextReply bool
	// Fail, when set, is returned by the next call of the named method.
	Fail map[string]error
	// Writes records every write as "method path".
	Writes []string
	// NoVersionInReply makes writes reply with an entry without a version,
	// like a WebDAV MOVE reply that carries no ETag.
	NoVersionInReply bool
}

// New returns an empty fake with the account root.
func New() *Fake {
	f := &Fake{items: map[string]*item{}, Requests: map[string]int{}, Fail: map[string]error{}, now: time.Now}
	f.items[""] = &item{id: "root", folder: true, root: true, version: 1}
	return f
}

func (f *Fake) newID() string { f.nextID++; return fmt.Sprintf("id%d", f.nextID) }

// --- Seeding and acting as a human ---------------------------------------

// Put creates or overwrites a file as a human would, creating parents.
func (f *Fake) Put(p string, data string) adapter.Entry {
	f.mu.Lock()
	defer f.mu.Unlock()
	p = names.NFC(p)
	f.mkParents(p)
	it, ok := f.items[p]
	if !ok {
		it = &item{id: f.newID()}
		f.items[p] = it
	}
	it.data = []byte(data)
	it.version++
	it.modified = f.now()
	it.by = "human"
	return f.entry(p, it)
}

// PutRaw stores a name exactly as given, without NFC (an NFD name).
func (f *Fake) PutRaw(p, data string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.items[p] = &item{id: f.newID(), data: []byte(data), version: 1, modified: f.now()}
}

// Folder creates a folder (and parents) as a human would.
func (f *Fake) Folder(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkParents(p + "/x")
}

// TeamFolder creates a top-level folder that can never be moved.
func (f *Fake) TeamFolder(p string) {
	f.Folder(p)
	f.mu.Lock()
	f.items[p].root = true
	f.mu.Unlock()
}

// HumanRename moves an item as a human would (ids stay).
func (f *Fake) HumanRename(src, dst string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mkParents(dst)
	for p, it := range f.items {
		if p == src || strings.HasPrefix(p, src+"/") {
			delete(f.items, p)
			f.items[dst+strings.TrimPrefix(p, src)] = it
		}
	}
}

// HumanDelete removes an item and everything below.
func (f *Fake) HumanDelete(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for q := range f.items {
		if q == p || strings.HasPrefix(q, p+"/") {
			delete(f.items, q)
		}
	}
}

// SetEditing marks a file as open in an editor ("editing", "lock",
// "checkout"); "" clears it.
func (f *Fake) SetEditing(p, how string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, ok := f.items[p]; ok {
		it.editing = how
	}
}

// SetReadOnly takes away write permission on a path.
func (f *Fake) SetReadOnly(p string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if it, ok := f.items[p]; ok {
		it.readOnly = true
	}
}

// Content returns a file's bytes and whether it exists.
func (f *Fake) Content(p string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	it, ok := f.items[p]
	if !ok || it.folder {
		return "", false
	}
	return string(it.data), true
}

// Paths lists every path, sorted.
func (f *Fake) Paths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p := range f.items {
		if p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (f *Fake) mkParents(p string) {
	dir := names.Dir(p)
	if dir == "" {
		return
	}
	segs := strings.Split(dir, "/")
	for i := range segs {
		q := strings.Join(segs[:i+1], "/")
		if _, ok := f.items[q]; !ok {
			f.items[q] = &item{id: f.newID(), folder: true, version: 1, modified: f.now()}
		}
	}
}

func topRoot(p string) string {
	seg, _, _ := strings.Cut(p, "/")
	return seg
}

func (f *Fake) entry(p string, it *item) adapter.Entry {
	e := adapter.Entry{
		Path: p, Kind: adapter.KindFile, Size: int64(len(it.data)), Modified: it.modified,
		Version: fmt.Sprintf("\"v%d-%s\"", it.version, it.id), ID: it.id, ModifiedBy: it.by,
		Editing: it.editing, Writable: !it.readOnly, Root: it.root || p == "",
		WebURL: "https://fake.example/f/" + it.id,
	}
	if top := topRoot(p); top != "" {
		if t, ok := f.items[top]; ok && t.root {
			e.TopRoot = top
		}
	}
	if it.folder {
		e.Kind = adapter.KindFolder
		e.Size = 0
	} else {
		sum := sha256.Sum256(it.data)
		e.Hash = &adapter.Hash{Alg: "sha256", Value: hex.EncodeToString(sum[:])}
	}
	return e
}

func (f *Fake) begin(method string) error {
	f.Requests[method]++
	if err, ok := f.Fail[method]; ok && err != nil {
		delete(f.Fail, method)
		return err
	}
	return nil
}

// lostReply applies after a write took effect.
func (f *Fake) lostReply() error {
	if f.LoseNextReply {
		f.LoseNextReply = false
		return errs.New(errs.OutcomeUnknown, "")
	}
	return nil
}

func (f *Fake) parentOK(p string) error {
	parent, ok := f.items[names.Dir(p)]
	if !ok || !parent.folder {
		return errs.New(errs.NoFolder, "")
	}
	if parent.readOnly {
		return errs.New(errs.Forbidden, "")
	}
	return nil
}

// --- adapter.Adapter -------------------------------------------------------

func (f *Fake) Capabilities() adapter.Capabilities {
	return adapter.Capabilities{ContentSearch: true, ModifiedBy: true, EditingVisible: true, Hash: "sha256"}
}

func (f *Fake) Stat(_ context.Context, p string) (adapter.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Stat"); err != nil {
		return adapter.Entry{}, err
	}
	it, ok := f.items[p]
	if !ok {
		return adapter.Entry{}, errs.New(errs.NotFound, "")
	}
	return f.entry(p, it), nil
}

func (f *Fake) List(_ context.Context, dir, _ string) ([]adapter.Entry, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("List"); err != nil {
		return nil, "", err
	}
	d, ok := f.items[dir]
	if !ok {
		return nil, "", errs.New(errs.NotFound, "")
	}
	if !d.folder {
		return nil, "", errs.New(errs.Usage, "").Msg("not a folder")
	}
	var out []adapter.Entry
	for p, it := range f.items {
		if p != "" && names.Dir(p) == dir {
			out = append(out, f.entry(p, it))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, "", nil
}

func (f *Fake) Search(_ context.Context, q adapter.Query) ([]adapter.Entry, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Search"); err != nil {
		return nil, false, err
	}
	var out []adapter.Entry
	needle := names.Fold(q.Text)
	for p, it := range f.items {
		if p == "" || (q.In != "" && !strings.HasPrefix(p, q.In+"/")) {
			continue
		}
		hit := strings.Contains(names.Fold(names.Base(p)), needle)
		if !hit && q.Content && !it.folder {
			hit = strings.Contains(names.Fold(string(it.data)), needle)
		}
		if hit {
			out = append(out, f.entry(p, it))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	if q.Limit > 0 && len(out) > q.Limit {
		return out[:q.Limit], true, nil
	}
	return out, false, nil
}

func (f *Fake) Download(_ context.Context, p string, w io.Writer) (adapter.Entry, error) {
	f.mu.Lock()
	if err := f.begin("Download"); err != nil {
		f.mu.Unlock()
		return adapter.Entry{}, err
	}
	it, ok := f.items[p]
	if !ok {
		f.mu.Unlock()
		return adapter.Entry{}, errs.New(errs.NotFound, "")
	}
	if it.folder {
		f.mu.Unlock()
		return adapter.Entry{}, errs.New(errs.Usage, "").Msg("is a folder")
	}
	data := append([]byte(nil), it.data...)
	e := f.entry(p, it)
	hook := f.BeforeDownloadReturns
	f.mu.Unlock()
	if hook != nil {
		hook(p)
	}
	if _, err := w.Write(data); err != nil {
		return adapter.Entry{}, err
	}
	return e, nil
}

func readBody(b adapter.Body) ([]byte, error) {
	buf := make([]byte, b.Size())
	if _, err := b.ReadAt(buf, 0); err != nil && err != io.EOF {
		return nil, err
	}
	return buf, nil
}

func (f *Fake) Replace(_ context.Context, p string, base adapter.Entry, body adapter.Body) (adapter.Entry, error) {
	data, err := readBody(body)
	if err != nil {
		return adapter.Entry{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Replace"); err != nil {
		return adapter.Entry{}, err
	}
	if base.Version == "" {
		return adapter.Entry{}, errs.New(errs.Refused, "no_precondition")
	}
	it, ok := f.items[p]
	if !ok || it.folder {
		// Where did it go? Look the id up.
		for q, other := range f.items {
			if other.id == base.ID && base.ID != "" {
				return adapter.Entry{}, errs.New(errs.Gone, "moved").With("new_path", q)
			}
		}
		return adapter.Entry{}, errs.New(errs.Gone, "deleted")
	}
	if it.id != base.ID && base.ID != "" {
		// Same path, another item: someone replaced it.
		return adapter.Entry{}, errs.New(errs.Changed, "")
	}
	if f.entry(p, it).Version != base.Version {
		return adapter.Entry{}, errs.New(errs.Changed, "")
	}
	if it.editing != "" {
		return adapter.Entry{}, errs.New(errs.Locked, it.editing)
	}
	if it.readOnly {
		return adapter.Entry{}, errs.New(errs.Forbidden, "")
	}
	it.data = data
	it.version++
	it.modified = f.now()
	it.by = "agent"
	f.Writes = append(f.Writes, "Replace "+p)
	if err := f.lostReply(); err != nil {
		return adapter.Entry{}, err
	}
	return f.reply(p, it), nil
}

func (f *Fake) Create(_ context.Context, p string, body adapter.Body) (adapter.Entry, error) {
	data, err := readBody(body)
	if err != nil {
		return adapter.Entry{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Create"); err != nil {
		return adapter.Entry{}, err
	}
	if _, ok := f.items[p]; ok {
		return adapter.Entry{}, errs.New(errs.Exists, "")
	}
	if err := f.parentOK(p); err != nil {
		return adapter.Entry{}, err
	}
	it := &item{id: f.newID(), data: data, version: 1, modified: f.now(), by: "agent"}
	f.items[p] = it
	f.Writes = append(f.Writes, "Create "+p)
	if err := f.lostReply(); err != nil {
		return adapter.Entry{}, err
	}
	return f.reply(p, it), nil
}

func (f *Fake) Mkdir(_ context.Context, p string) (adapter.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Mkdir"); err != nil {
		return adapter.Entry{}, err
	}
	if _, ok := f.items[p]; ok {
		return adapter.Entry{}, errs.New(errs.Exists, "")
	}
	if err := f.parentOK(p); err != nil {
		return adapter.Entry{}, err
	}
	it := &item{id: f.newID(), folder: true, version: 1, modified: f.now(), by: "agent"}
	f.items[p] = it
	f.Writes = append(f.Writes, "Mkdir "+p)
	if err := f.lostReply(); err != nil {
		return adapter.Entry{}, err
	}
	return f.entry(p, it), nil
}

func (f *Fake) Move(_ context.Context, src adapter.Entry, dst string) (adapter.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Move"); err != nil {
		return adapter.Entry{}, err
	}
	it, ok := f.items[src.Path]
	if !ok || (src.ID != "" && it.id != src.ID) {
		return adapter.Entry{}, errs.New(errs.Gone, "")
	}
	if src.Version != "" && f.entry(src.Path, it).Version != src.Version {
		return adapter.Entry{}, errs.New(errs.Changed, "")
	}
	if it.root {
		return adapter.Entry{}, errs.New(errs.Refused, "root")
	}
	if it.editing != "" {
		return adapter.Entry{}, errs.New(errs.Locked, it.editing)
	}
	if _, ok := f.items[dst]; ok {
		return adapter.Entry{}, errs.New(errs.Exists, "")
	}
	if err := f.parentOK(dst); err != nil {
		return adapter.Entry{}, err
	}
	for p, x := range f.items {
		if p == src.Path || strings.HasPrefix(p, src.Path+"/") {
			delete(f.items, p)
			f.items[dst+strings.TrimPrefix(p, src.Path)] = x
		}
	}
	f.Writes = append(f.Writes, "Move "+src.Path+" -> "+dst)
	if err := f.lostReply(); err != nil {
		return adapter.Entry{}, err
	}
	return f.reply(dst, it), nil
}

func (f *Fake) reply(p string, it *item) adapter.Entry {
	e := f.entry(p, it)
	if f.NoVersionInReply {
		e.Version = ""
	}
	return e
}

func (f *Fake) Reconcile(_ context.Context, op adapter.Op) (string, adapter.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("Reconcile"); err != nil {
		return "", adapter.Entry{}, err
	}
	switch op.Type {
	case "create", "replace":
		it, ok := f.items[op.Path]
		if ok && !it.folder {
			sum := sha256.Sum256(it.data)
			if hex.EncodeToString(sum[:]) == op.SHA256 && int64(len(it.data)) == op.Size {
				return adapter.Arrived, f.entry(op.Path, it), nil
			}
		}
		return adapter.NotArrived, adapter.Entry{}, nil
	case "mkdir":
		if it, ok := f.items[op.Path]; ok && it.folder {
			return adapter.Arrived, f.entry(op.Path, it), nil
		}
		return adapter.NotArrived, adapter.Entry{}, nil
	case "move":
		if op.Base != nil {
			if it, ok := f.items[op.Dest]; ok && it.id == op.Base.ID {
				return adapter.Arrived, f.entry(op.Dest, it), nil
			}
		}
		return adapter.NotArrived, adapter.Entry{}, nil
	}
	return adapter.NotArrived, adapter.Entry{}, nil
}

func (f *Fake) Abandon(context.Context, adapter.Op) error { return nil }

// Bytes is a Body over a byte slice.
type Bytes struct{ *bytes.Reader }

// NewBody wraps data as a Body.
func NewBody(data string) Bytes { return Bytes{bytes.NewReader([]byte(data))} }

var _ adapter.Adapter = (*Fake)(nil)
