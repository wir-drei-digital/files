package copies

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/wir-drei-digital/files/internal/names"
)

// Local states of a copy. Remote-dependent states (behind, conflict) are
// decided by the caller after asking the backend.
const (
	StateNone         = "none"
	StateClean        = "clean"
	StateModified     = "modified"
	StateNew          = "new"
	StateMissing      = "missing"
	StateOtherAccount = "other_account"
	StateUnknown      = "unknown"
)

// FileState is what the local side knows about one remote path.
type FileState struct {
	Path   string
	State  string
	Record *Record
	SHA256 string
	Size   int64
}

// Classify looks at one path locally. It trusts an unchanged size and mtime,
// which is good enough for counting; before replacing or deleting a local
// file use ClassifyStrict.
func (s *Store) Classify(remote string) (FileState, error) { return s.classify(remote, false) }

// ClassifyStrict always hashes the local file.
func (s *Store) ClassifyStrict(remote string) (FileState, error) { return s.classify(remote, true) }

func (s *Store) classify(remote string, strict bool) (FileState, error) {
	fsx := FileState{Path: remote}
	rec, twin, err := s.Get(remote)
	if err != nil {
		return fsx, err
	}
	if twin != nil {
		fsx.State = StateUnknown
		return fsx, nil
	}
	fsx.Record = rec
	fi, statErr := os.Lstat(s.Local(remote))
	exists := statErr == nil && fi.Mode().IsRegular()
	switch {
	case rec == nil && !exists:
		fsx.State = StateNone
	case rec == nil:
		fsx.State = StateNew
	case !s.Owns(rec.Account) && !exists:
		// The copy is gone, nothing of the other account is left here.
		fsx.State, fsx.Record = StateNone, nil
	case !s.Owns(rec.Account):
		fsx.State = StateOtherAccount
	case !exists:
		fsx.State = StateMissing
	default:
		if !strict && fi.Size() == rec.Size && fi.ModTime().Equal(rec.MTime) {
			fsx.State, fsx.SHA256, fsx.Size = StateClean, rec.SHA256, rec.Size
			return fsx, nil
		}
		sum, n, err := Hash(s.Local(remote))
		if err != nil {
			return fsx, err
		}
		fsx.SHA256, fsx.Size = sum, n
		if sum == rec.SHA256 {
			fsx.State = StateClean
		} else {
			fsx.State = StateModified
		}
	}
	return fsx, nil
}

// Walk returns the remote paths of every regular local file under dir
// (remote path, "" for the root), skipping .files. Directories are not
// returned.
func (s *Store) Walk(dir string) ([]string, error) {
	var out []string
	start := s.Local(dir)
	err := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() && d.Name() == MetaDir && filepath.Dir(p) == s.Root {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if r, ok := s.Remote(p); ok {
			out = append(out, r)
		}
		return nil
	})
	return out, err
}

// Under reports whether p is dir or below it (remote paths).
func Under(p, dir string) bool {
	return dir == "" || p == dir || strings.HasPrefix(p, dir+"/")
}

// Overview is the local picture of a subtree: every copy and every
// untracked file, with local renames paired up.
type Overview struct {
	Files []FileState
	// Renamed maps a missing copy's path to the new local path that has
	// its exact size and SHA-256.
	Renamed map[string]string
}

// Scan builds the overview of dir.
func (s *Store) Scan(dir string) (*Overview, error) {
	ov := &Overview{Renamed: map[string]string{}}
	seen := map[string]bool{}
	recs, err := s.All()
	if err != nil {
		return nil, err
	}
	for _, r := range recs {
		if !Under(r.Path, dir) {
			continue
		}
		st, err := s.Classify(r.Path)
		if err != nil {
			return nil, err
		}
		seen[r.Path] = true
		ov.Files = append(ov.Files, st)
	}
	paths, err := s.Walk(dir)
	if err != nil {
		return nil, err
	}
	var news []FileState
	for _, p := range paths {
		if seen[p] || names.IsSide(p) || names.Scratch(names.Base(p)) {
			continue
		}
		st, err := s.Classify(p)
		if err != nil {
			return nil, err
		}
		ov.Files = append(ov.Files, st)
		if st.State == StateNew {
			news = append(news, st)
		}
	}
	// Pair missing copies with new files of identical content.
	for _, f := range ov.Files {
		if f.State != StateMissing {
			continue
		}
		for i := range news {
			n := &news[i]
			if n.SHA256 == "" {
				sum, size, err := Hash(s.Local(n.Path))
				if err != nil {
					continue
				}
				n.SHA256, n.Size = sum, size
			}
			if n.Size == f.Record.Size && n.SHA256 == f.Record.SHA256 {
				ov.Renamed[f.Path] = n.Path
				n.SHA256 = "\x00used" // one new file pairs with one copy
				break
			}
		}
	}
	return ov, nil
}

// RenamedFrom returns the missing copy a new local file was renamed from.
func (ov *Overview) RenamedFrom(newPath string) (string, bool) {
	for old, n := range ov.Renamed {
		if n == newPath {
			return old, true
		}
	}
	return "", false
}

// CopiesBytes sums the sizes of every recorded copy that still exists.
func (s *Store) CopiesBytes() (int64, error) {
	recs, err := s.All()
	if err != nil {
		return 0, err
	}
	var total int64
	for _, r := range recs {
		if fi, err := os.Stat(s.Local(r.Path)); err == nil {
			total += fi.Size()
		}
	}
	return total, nil
}
