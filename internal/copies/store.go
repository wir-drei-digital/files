// Package copies keeps the local side of an account: the copies under its
// root, one state record per copy under <root>/.files/state, the journal of
// writes in flight under .files/ops, and scratch space under .files/tmp.
//
// Which copy belongs to which original is decided by the path exactly as
// recorded, never by inode: editors save through a temp file, and a restarted
// container sees new inode numbers for every file. A copy whose path is gone
// is found again by size and SHA-256 (local_rename).
package copies

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/names"
)

// MetaDir is the name of the state folder under every copies root.
const MetaDir = ".files"

// Record is the state of one copy.
type Record struct {
	// Path is the remote path, exactly (bytes, case, NFC).
	Path string `json:"path"`
	// Base is the remote entry the copy was pulled from.
	Base adapter.Entry `json:"base"`
	// SHA256 and Size describe the local bytes as pulled or pushed.
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	// MTime is the local modification time as written, a shortcut that
	// spares hashing an untouched file.
	MTime     time.Time `json:"mtime"`
	PulledAt  time.Time `json:"pulled_at"`
	CheckedAt time.Time `json:"checked_at"`
	// Account guards against a copy carried over from another account.
	Account string `json:"account"`
}

// Store is the local side of one account.
type Store struct {
	Root    string
	Account string
	Now     func() time.Time
}

// Open prepares the meta folders.
func Open(root, account string) (*Store, error) {
	s := &Store{Root: root, Account: account, Now: time.Now}
	for _, d := range []string{"state", "ops", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, MetaDir, d), 0o700); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Meta returns a path under .files.
func (s *Store) Meta(elem ...string) string {
	return filepath.Join(append([]string{s.Root, MetaDir}, elem...)...)
}

// Local maps a remote path to the local file path.
func (s *Store) Local(remote string) string {
	return filepath.Join(s.Root, filepath.FromSlash(remote))
}

// Remote maps a local file path under the root to the remote path.
func (s *Store) Remote(local string) (string, bool) {
	rel, err := filepath.Rel(s.Root, local)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	if rel == "." {
		return "", true
	}
	return names.NFC(filepath.ToSlash(rel)), true
}

func key(remote string) string {
	sum := sha256.Sum256([]byte(names.Fold(remote)))
	return hex.EncodeToString(sum[:16])
}

func (s *Store) recordPath(remote string) string { return s.Meta("state", key(remote)+".json") }

// Get returns the record stored under the folded name of remote. A record
// with another exact path is a twin, not this copy: ok is false then and
// twin carries it.
func (s *Store) Get(remote string) (rec *Record, twin *Record, err error) {
	b, err := os.ReadFile(s.recordPath(remote))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, nil, fmt.Errorf("state of %s is unreadable: %w", remote, err)
	}
	if r.Path != remote {
		return nil, &r, nil
	}
	return &r, nil, nil
}

// Put writes a record atomically.
func (s *Store) Put(r *Record) error {
	r.Account = s.Account
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return WriteAtomic(s.recordPath(r.Path), s.Meta("tmp"), b)
}

// Delete removes a record.
func (s *Store) Delete(remote string) error {
	err := os.Remove(s.recordPath(remote))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// All returns every record, sorted by path.
func (s *Store) All() ([]*Record, error) {
	ents, err := os.ReadDir(s.Meta("state"))
	if err != nil {
		return nil, err
	}
	var out []*Record
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(s.Meta("state", e.Name()))
		if err != nil {
			return nil, err
		}
		var r Record
		if json.Unmarshal(b, &r) == nil {
			out = append(out, &r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// WriteAtomic writes data to path through a temp file in tmpDir, with
// fsync, then renames it into place.
func WriteAtomic(path, tmpDir string, data []byte) error {
	f, err := os.CreateTemp(tmpDir, "w-*")
	if err != nil {
		return err
	}
	name := f.Name()
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(name)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// Hash returns the SHA-256 and size of a local file.
func Hash(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// CleanTmp removes leftovers in .files/tmp.
func (s *Store) CleanTmp() {
	ents, _ := os.ReadDir(s.Meta("tmp"))
	for _, e := range ents {
		os.RemoveAll(s.Meta("tmp", e.Name()))
	}
}
