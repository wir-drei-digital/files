// Package adapter defines what a storage backend (Nextcloud, kDrive,
// SharePoint) must offer. The interface has no way to write without a
// precondition: Replace needs the base the copy was pulled from, Create,
// Mkdir and Move never land on an existing name.
//
// Errors returned by adapters are *errs.Error with the contract's kinds.
package adapter

import (
	"context"
	"io"
	"time"
)

// Kind of an entry.
const (
	KindFile   = "file"
	KindFolder = "folder"
)

// Hash is a content hash the backend reports (Graph quickXorHash, kDrive
// xxh3, a plain sha256 in the fake).
type Hash struct {
	Alg   string `json:"alg"`
	Value string `json:"value"`
}

// Entry describes one item in the backend.
type Entry struct {
	Path     string    `json:"path"`
	Kind     string    `json:"kind"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	// Version is opaque to files: an ETag, a cTag, a revision.
	Version string `json:"version"`
	// ID is the backend's stable id (oc:fileid, kDrive id, Graph id).
	ID   string `json:"id,omitempty"`
	Hash *Hash  `json:"hash,omitempty"`
	// WebURL opens the item in the backend's web app.
	WebURL     string `json:"web_url,omitempty"`
	ModifiedBy string `json:"modified_by,omitempty"`
	// Editing is set when the backend reports an open edit or a lock:
	// "editing", "lock" or "checkout".
	Editing  string `json:"editing,omitempty"`
	Writable bool   `json:"writable"`
	// Root marks an item that is never moved: the account root, a team
	// folder, a library, a share.
	Root bool `json:"root,omitempty"`
	// TopRoot is the path of the top-level folder (team folder, share,
	// library, private area) the item lives under; moves stay inside one.
	TopRoot string `json:"top_root,omitempty"`
}

// IsDir reports a folder.
func (e Entry) IsDir() bool { return e.Kind == KindFolder }

// Capabilities says what an adapter can do. Commands ask this, never the
// backend's name.
type Capabilities struct {
	ContentSearch  bool `json:"content_search"`
	ModifiedBy     bool `json:"modified_by"`
	EditingVisible bool `json:"editing_visible"`
	// MaxSingleUpload is the largest file one request can write; 0 = no limit.
	MaxSingleUpload int64  `json:"max_single_upload"`
	Chunked         bool   `json:"chunked"`
	Hash            string `json:"hash,omitempty"`
	// ResidualRisk names a known gap, e.g. two writes in the same second.
	ResidualRisk string `json:"residual_risk,omitempty"`
}

// Body is a repeatable upload body, so a failed chunk can be sent again.
type Body interface {
	io.ReaderAt
	Size() int64
}

// Query is a search.
type Query struct {
	Text    string
	In      string
	Content bool
	Limit   int
}

// Op is one journal entry: an upload or a reorganisation written down
// before it is sent, so a lost reply can be cleared up on the next call.
type Op struct {
	ID     string `json:"id"`
	Type   string `json:"type"` // replace, create, mkdir, move
	Path   string `json:"path"`
	Dest   string `json:"dest,omitempty"`
	Base   *Entry `json:"base,omitempty"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// Upload is backend state for Abandon (an upload folder, a session).
	Upload  string    `json:"upload,omitempty"`
	Started time.Time `json:"started"`
	// Account is who sent the op, set by the journal.
	Account string `json:"account,omitempty"`
}

// Outcome of Reconcile.
const (
	Arrived    = "arrived"     // the op took effect; the entry is the result
	NotArrived = "not_arrived" // nothing happened; safe to retry
)

// Adapter is one backend, bound to one account.
type Adapter interface {
	Capabilities() Capabilities
	Stat(ctx context.Context, path string) (Entry, error)
	// List returns one level. cursor "" starts; a returned "" ends.
	List(ctx context.Context, dir, cursor string) ([]Entry, string, error)
	// Search returns hits and whether there were more than the limit.
	Search(ctx context.Context, q Query) ([]Entry, bool, error)
	// Download writes the bytes to w and returns the entry describing
	// exactly those bytes, or busy/version_unstable.
	Download(ctx context.Context, path string, w io.Writer) (Entry, error)
	// Replace writes body over path only while path is still at base.
	Replace(ctx context.Context, path string, base Entry, body Body) (Entry, error)
	// Create writes a new file; exists when the name is taken.
	Create(ctx context.Context, path string, body Body) (Entry, error)
	// Mkdir makes one folder; exists when the name is taken, no_folder when
	// the parent is missing.
	Mkdir(ctx context.Context, path string) (Entry, error)
	// Move renames or moves src to dst, never onto an existing item.
	Move(ctx context.Context, src Entry, dst string) (Entry, error)
	// Reconcile tells what became of an op without a reply.
	Reconcile(ctx context.Context, op Op) (string, Entry, error)
	// Abandon cleans up what an op left behind (an upload folder).
	Abandon(ctx context.Context, op Op) error
}

type opKey struct{}

// WithOp carries the journalled op to the adapter, so an upload can use the
// upload id written down before anything was sent.
func WithOp(ctx context.Context, op Op) context.Context { return context.WithValue(ctx, opKey{}, op) }

// OpFrom returns the op WithOp attached.
func OpFrom(ctx context.Context) (Op, bool) {
	op, ok := ctx.Value(opKey{}).(Op)
	return op, ok
}
