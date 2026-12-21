package copies

import (
	"os"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter"
)

const (
	anna = "nextcloud:cloud.example.ch/anna"
	bert = "nextcloud:cloud.example.ch/bert"
)

func as(t *testing.T, root, identity string) *Store {
	t.Helper()
	s, err := Open(root, "nextcloud")
	if err != nil {
		t.Fatal(err)
	}
	s.Identity = identity
	return s
}

// pulled puts a copy with a record under s.
func pulled(t *testing.T, s *Store, path, text string) {
	t.Helper()
	if err := os.WriteFile(s.Local(path), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, n, err := Hash(s.Local(path))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(&Record{Path: path, SHA256: sum, Size: n, MTime: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
}

func state(t *testing.T, s *Store, path string) string {
	t.Helper()
	fs, err := s.Classify(path)
	if err != nil {
		t.Fatal(err)
	}
	return fs.State
}

func TestCopyBelongsToTheSignIn(t *testing.T) {
	root := t.TempDir()
	pulled(t, as(t, root, anna), "a.txt", "v1")
	for identity, want := range map[string]string{anna: StateClean, bert: StateOtherAccount, "": StateClean} {
		if got := state(t, as(t, root, identity), "a.txt"); got != want {
			t.Errorf("identity %q: %s, want %s", identity, got, want)
		}
	}
}

func TestRecordFromV010IsOwn(t *testing.T) {
	root := t.TempDir()
	old := as(t, root, "") // v0.1.0 wrote the account's name
	pulled(t, old, "a.txt", "v1")
	s := as(t, root, anna)
	if got := state(t, s, "a.txt"); got != StateClean {
		t.Fatalf("%s", got)
	}
	rec, _, _ := s.Get("a.txt")
	if err := s.Put(rec); err != nil {
		t.Fatal(err)
	}
	if got := state(t, as(t, root, bert), "a.txt"); got != StateOtherAccount {
		t.Fatalf("after the next write the copy is bound: %s", got)
	}
}

func TestDeletedForeignCopyFreesItsPath(t *testing.T) {
	root := t.TempDir()
	a := as(t, root, anna)
	pulled(t, a, "a.txt", "v1")
	os.Remove(a.Local("a.txt"))
	fs, err := as(t, root, bert).Classify("a.txt")
	if err != nil || fs.State != StateNone || fs.Record != nil {
		t.Fatalf("%+v %v", fs, err)
	}
}

func TestForeignOpStaysForItsAccount(t *testing.T) {
	root := t.TempDir()
	a := as(t, root, anna)
	if err := a.Begin(adapter.Op{ID: "x", Type: "replace", Path: "a.txt"}); err != nil {
		t.Fatal(err)
	}
	if ops, _ := as(t, root, bert).Pending(); len(ops) != 0 {
		t.Fatalf("bert settles anna's write: %+v", ops)
	}
	if ops, _ := a.Pending(); len(ops) != 1 {
		t.Fatalf("anna lost her op: %+v", ops)
	}
}
