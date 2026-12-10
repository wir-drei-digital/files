// Package conformance is the shared test series every adapter must pass,
// against its fake and, with FILES_LIVE=1, against the real backend. It
// checks the promise of files at the adapter boundary: nothing is
// overwritten without a precondition, no move lands on an existing item,
// and a lost reply can be cleared up.
package conformance

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/wir-drei-digital/files/internal/adapter"
	"github.com/wir-drei-digital/files/internal/errs"
)

// Human acts on the backend as a person would, outside the adapter.
type Human interface {
	// Put creates or overwrites a file, creating parents.
	Put(path, data string)
	// Folder creates a folder and its parents.
	Folder(path string)
	// Rename moves an item.
	Rename(src, dst string)
}

// Env is one fresh backend for a test: an adapter bound to an account and a
// human with access to the same storage. Root is a folder unique to the
// test that every path lives under.
type Env struct {
	Adapter adapter.Adapter
	Human   Human
	Root    string
	// LoseNextReply, when the backend supports it, makes the next write
	// take effect and fail with outcome_unknown. nil skips the case.
	LoseNextReply func()
	// Edit, where the storage reports open edits, marks a file as open in an
	// editor. nil skips the case.
	Edit func(path string)
}

// Body wraps a string as an upload body.
func Body(s string) adapter.Body { return bytes.NewReader([]byte(s)) }

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

var ctx = context.Background()

func download(t *testing.T, a adapter.Adapter, p string) (string, adapter.Entry) {
	t.Helper()
	var b bytes.Buffer
	e, err := a.Download(ctx, p, &b)
	if err != nil {
		t.Fatalf("download %s: %v", p, err)
	}
	return b.String(), e
}

func wantKind(t *testing.T, err error, kind string) {
	t.Helper()
	if !errs.Is(err, kind) {
		t.Fatalf("want %s, got %v", kind, err)
	}
}

// Run runs every case; newEnv returns a fresh environment per case.
func Run(t *testing.T, newEnv func(t *testing.T) Env) {
	cases := []struct {
		name string
		fn   func(t *testing.T, e Env)
	}{
		{"HumanChangeSincePull", humanChangeSincePull},
		{"ReplaceAtBase", replaceAtBase},
		{"DownloadDescribesItsBytes", downloadDescribesItsBytes},
		{"CreateNeverOverwrites", createNeverOverwrites},
		{"ReplaceAfterHumanRename", replaceAfterHumanRename},
		{"MoveNeverOverwrites", moveNeverOverwrites},
		{"MoveOfRenamedSource", moveOfRenamedSource},
		{"MkdirExisting", mkdirExisting},
		{"CreateInRenamedParent", createInRenamedParent},
		{"LostReply", lostReply},
		{"OpenEditBlocksWrites", openEditBlocksWrites},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.fn(t, newEnv(t)) })
	}
}

func p(e Env, rest string) string {
	if e.Root == "" {
		return rest
	}
	return e.Root + "/" + rest
}

func humanChangeSincePull(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "v1")
	_, base := download(t, e.Adapter, p(e, "A.txt"))
	e.Human.Put(p(e, "A.txt"), "human")
	_, err := e.Adapter.Replace(ctx, p(e, "A.txt"), base, Body("agent"))
	wantKind(t, err, errs.Changed)
	if got, _ := download(t, e.Adapter, p(e, "A.txt")); got != "human" {
		t.Fatalf("human change lost: %q", got)
	}
}

func replaceAtBase(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "v1")
	_, base := download(t, e.Adapter, p(e, "A.txt"))
	ne, err := e.Adapter.Replace(ctx, p(e, "A.txt"), base, Body("agent"))
	if err != nil {
		t.Fatal(err)
	}
	if ne.Version == base.Version {
		t.Fatal("version did not change on write")
	}
	got, de := download(t, e.Adapter, p(e, "A.txt"))
	if got != "agent" || de.Version != ne.Version {
		t.Fatalf("after replace: %q %s vs %s", got, de.Version, ne.Version)
	}
}

func downloadDescribesItsBytes(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "v1")
	got, de := download(t, e.Adapter, p(e, "A.txt"))
	st, err := e.Adapter.Stat(ctx, p(e, "A.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "v1" || de.Size != 2 || de.Version != st.Version {
		t.Fatalf("download entry %+v vs stat %+v", de, st)
	}
}

func createNeverOverwrites(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "human")
	_, err := e.Adapter.Create(ctx, p(e, "A.txt"), Body("agent"))
	wantKind(t, err, errs.Exists)
	if got, _ := download(t, e.Adapter, p(e, "A.txt")); got != "human" {
		t.Fatalf("overwritten: %q", got)
	}
}

func replaceAfterHumanRename(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "v1")
	_, base := download(t, e.Adapter, p(e, "A.txt"))
	e.Human.Rename(p(e, "A.txt"), p(e, "B.txt"))
	_, err := e.Adapter.Replace(ctx, p(e, "A.txt"), base, Body("agent"))
	if !errs.Is(err, errs.Gone) && !errs.Is(err, errs.Changed) {
		t.Fatalf("want gone, got %v", err)
	}
	if got, _ := download(t, e.Adapter, p(e, "B.txt")); got != "v1" {
		t.Fatalf("renamed file changed: %q", got)
	}
}

func moveNeverOverwrites(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "a")
	e.Human.Put(p(e, "B.txt"), "b")
	src, err := e.Adapter.Stat(ctx, p(e, "A.txt"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Adapter.Move(ctx, src, p(e, "B.txt"))
	wantKind(t, err, errs.Exists)
	a, _ := download(t, e.Adapter, p(e, "A.txt"))
	b, _ := download(t, e.Adapter, p(e, "B.txt"))
	if a != "a" || b != "b" {
		t.Fatalf("after refused move: %q %q", a, b)
	}
}

func moveOfRenamedSource(t *testing.T, e Env) {
	e.Human.Put(p(e, "A.txt"), "a")
	src, _ := e.Adapter.Stat(ctx, p(e, "A.txt"))
	e.Human.Rename(p(e, "A.txt"), p(e, "A2.txt"))
	_, err := e.Adapter.Move(ctx, src, p(e, "C.txt"))
	if err == nil {
		t.Fatal("moved a source a human renamed")
	}
	if _, err := e.Adapter.Stat(ctx, p(e, "C.txt")); !errs.Is(err, errs.NotFound) {
		t.Fatalf("target exists after failed move: %v", err)
	}
}

func mkdirExisting(t *testing.T, e Env) {
	e.Human.Folder(p(e, "Ordner"))
	_, err := e.Adapter.Mkdir(ctx, p(e, "Ordner"))
	wantKind(t, err, errs.Exists)
	_, err = e.Adapter.Mkdir(ctx, p(e, "Fehlt/Neu"))
	wantKind(t, err, errs.NoFolder)
}

func createInRenamedParent(t *testing.T, e Env) {
	e.Human.Folder(p(e, "Alt"))
	e.Human.Rename(p(e, "Alt"), p(e, "Neu"))
	_, err := e.Adapter.Create(ctx, p(e, "Alt/X.txt"), Body("x"))
	wantKind(t, err, errs.NoFolder)
	if _, err := e.Adapter.Stat(ctx, p(e, "Neu/X.txt")); !errs.Is(err, errs.NotFound) {
		t.Fatal("landed in the renamed folder")
	}
}

func lostReply(t *testing.T, e Env) {
	if e.LoseNextReply == nil {
		t.Skip("backend cannot lose a reply on purpose")
	}
	e.Human.Folder(p(e, "L"))
	e.LoseNextReply()
	path := p(e, "L/N.txt")
	_, err := e.Adapter.Create(ctx, path, Body("mine"))
	wantKind(t, err, errs.OutcomeUnknown)
	op := adapter.Op{ID: "t", Type: "create", Path: path, Size: 4, SHA256: sum("mine")}
	outcome, _, err := e.Adapter.Reconcile(ctx, op)
	if err != nil || outcome != adapter.Arrived {
		t.Fatalf("reconcile: %s %v", outcome, err)
	}
	op.SHA256 = sum("other")
	if outcome, _, _ := e.Adapter.Reconcile(ctx, op); outcome != adapter.NotArrived {
		t.Fatal("foreign bytes taken as arrived")
	}
}

// openEditBlocksWrites: a replace and a move of a file open in an editor end
// with locked and write nothing.
func openEditBlocksWrites(t *testing.T, e Env) {
	if e.Edit == nil {
		t.Skip("the storage does not report open edits")
	}
	e.Human.Put(p(e, "Open.docx"), "v1")
	_, base := download(t, e.Adapter, p(e, "Open.docx"))
	e.Edit(p(e, "Open.docx"))
	_, err := e.Adapter.Replace(ctx, p(e, "Open.docx"), base, Body("agent"))
	wantKind(t, err, errs.Locked)
	src, err := e.Adapter.Stat(ctx, p(e, "Open.docx"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Adapter.Move(ctx, src, p(e, "Moved.docx"))
	wantKind(t, err, errs.Locked)
	if got, _ := download(t, e.Adapter, p(e, "Open.docx")); got != "v1" {
		t.Fatalf("content changed: %q", got)
	}
}
