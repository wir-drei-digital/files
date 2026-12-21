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
	// Path is the copy's path in NFC: the local name and the key.
	Path string `json:"path"`
	// Remote is the storage's exact spelling where it differs from Path (an
	// NFD name written by a Mac client); calls to the storage use it.
	Remote string `json:"remote_path,omitempty"`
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
	// Conflict is the kind the last push or pull of this copy ended with
	// (changed, gone), cleared by the next success. status counts it
	// without asking the storage.
	Conflict string `json:"conflict,omitempty"`
	// SideSHA256 is the hash of the storage-side file (remote) written next
	// to the copy by pull --side; drop removes that file unasked only while
	// it still has this hash.
	SideSHA256 string `json:"side_sha256,omitempty"`
}

// RemotePath is the path to address the storage with.
func (r *Record) RemotePath() string {
	if r.Remote != "" {
		return r.Remote
	}
	return r.Path
}

// Store is the local side of one account.
type Store struct {
	Root    string
	Account string
	// Identity is who is signed in (config.Account.Identity), "" when that is
	// not known. Records carry it.
	Identity string
	Now      func() time.Time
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

func (s *Store) owner() string {
	if s.Identity != "" {
		return s.Identity
	}
	return s.Account
}

// Owns reports whether a record or a journal entry with this owner belongs to
// whoever is signed in now. An identity contains a colon, an account name
// never does: v0.1.0 wrote the name, which counts as this account's own.
// Without a known identity nobody can be told apart.
func (s *Store) Owns(owner string) bool {
	switch {
	case owner == "" || owner == s.Account:
		return true
	case strings.Contains(owner, ":"):
		return s.Identity == "" || owner == s.Identity
	}
	return false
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
	r.Account = s.owner()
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

// ErrTaken is returned by Place when the target exists.
var ErrTaken = errors.New("local target taken")

// Place moves the file at from to a target that must not exist. It links,
// which fails on an existing name, and removes from; where the file system
// has no hard links it creates the target with O_EXCL and copies. It never
// replaces a file.
func Place(from, to string) error {
	if err := os.Link(from, to); err == nil {
		os.Remove(from)
		return nil
	} else if errors.Is(err, fs.ErrExist) {
		return ErrTaken
	}
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return ErrTaken
	}
	if err != nil {
		return err
	}
	src, err := os.Open(from)
	if err != nil {
		dst.Close()
		os.Remove(to)
		return err
	}
	defer src.Close()
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(to)
		return err
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		os.Remove(to)
		return err
	}
	if err := dst.Close(); err != nil {
		os.Remove(to)
		return err
	}
	os.Remove(from)
	return nil
}

// AccountState is remembered per account in .files/account.json.
type AccountState struct {
	// InvalidNames counts remote names the last pull could not fetch.
	InvalidNames int `json:"invalid_names"`
}

// LoadAccount reads the account state; a missing file is empty.
func (s *Store) LoadAccount() AccountState {
	var st AccountState
	if b, err := os.ReadFile(s.Meta("account.json")); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

// SaveAccount writes the account state.
func (s *Store) SaveAccount(st AccountState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return WriteAtomic(s.Meta("account.json"), s.Meta("tmp"), b)
}
