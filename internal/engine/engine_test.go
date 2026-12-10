package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/adapter/fake"
	"github.com/wir-drei-digital/files/internal/copies"
	"github.com/wir-drei-digital/files/internal/errs"
)

var ctx = context.Background()

func setup(t *testing.T) (*Account, *fake.Fake) {
	t.Helper()
	f := fake.New()
	f.TeamFolder("Brand")
	f.TeamFolder("Finance")
	st, err := copies.Open(t.TempDir(), "firma")
	if err != nil {
		t.Fatal(err)
	}
	a := &Account{
		Name: "firma", Backend: "fake", Adapter: f, Store: st,
		Policy:    Policy{AllowMove: true},
		FreeBytes: func(string) (int64, error) { return 100 << 30, nil },
	}
	return a, f
}

func write(t *testing.T, a *Account, p, data string) {
	t.Helper()
	l := a.Store.Local(p)
	os.MkdirAll(filepath.Dir(l), 0o755)
	// Write through a temp file and rename: a new inode, like Word.
	tmp := l + ".tmp-save"
	if err := os.WriteFile(tmp, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, l); err != nil {
		t.Fatal(err)
	}
	// Make sure the mtime differs from the recorded one.
	later := time.Now().Add(2 * time.Second)
	os.Chtimes(l, later, later)
}

func read(t *testing.T, a *Account, p string) string {
	t.Helper()
	b, err := os.ReadFile(a.Store.Local(p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func one(t *testing.T, rs []Result, p string) Result {
	t.Helper()
	for _, r := range rs {
		if r.Path == p {
			return r
		}
	}
	t.Fatalf("no result for %s in %+v", p, rs)
	return Result{}
}

// Review Focus 1: a human changes the file while the agent edits it.
func TestHumanChangeIsNeverOverwritten(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/Angebot.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand/Angebot.txt"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/Angebot.txt", "agent")
	f.Put("Brand/Angebot.txt", "human")
	rep, err := a.Push(ctx, []string{"Brand/Angebot.txt"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/Angebot.txt"); r.Kind != errs.Changed {
		t.Fatalf("want changed, got %+v", r)
	}
	if c, _ := f.Content("Brand/Angebot.txt"); c != "human" {
		t.Fatalf("human change lost: %q", c)
	}
	// --side: remote next to the copy, becomes the base; push then works.
	prep, err := a.Pull(ctx, []string{"Brand/Angebot.txt"}, PullMode{Side: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, prep.Results, "Brand/Angebot.txt"); r.Side != "Brand/Angebot (remote).txt" {
		t.Fatalf("side: %+v", r)
	}
	if read(t, a, "Brand/Angebot (remote).txt") != "human" {
		t.Fatal("side file content")
	}
	// Pushing before the merge is refused: the base is the person's
	// version now, so the agent's unmerged bytes would replace it.
	rep, err = a.Push(ctx, []string{"Brand"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/Angebot.txt"); r.Reason != "unmerged_side" {
		t.Fatalf("want unmerged_side, got %+v", r)
	}
	write(t, a, "Brand/Angebot.txt", "human+agent")
	// A folder drop removes the untouched side file, and only that.
	drep, err := a.Drop(ctx, []string{"Brand/Angebot (remote).txt"})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, drep.Results, "Brand/Angebot (remote).txt"); r.Result != "ok" {
		t.Fatalf("drop side: %+v", drep.Results)
	}
	if read(t, a, "Brand/Angebot.txt") != "human+agent" {
		t.Fatal("drop touched the copy")
	}
	rep, err = a.Push(ctx, []string{"Brand"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/Angebot.txt"); r.Result != "ok" {
		t.Fatalf("push after side: %+v", rep.Results)
	}
	for _, w := range f.Paths() {
		if w == "Brand/Angebot (remote).txt" {
			t.Fatal("side file went out")
		}
	}
	if c, _ := f.Content("Brand/Angebot.txt"); c != "human+agent" {
		t.Fatalf("merged content: %q", c)
	}
}

// Review Focus 28: --theirs starts over from the human's version.
func TestPullTheirs(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.docx", "v1")
	a.Pull(ctx, []string{"Brand/A.docx"}, PullMode{})
	write(t, a, "Brand/A.docx", "agent")
	f.Put("Brand/A.docx", "human")
	a.Lang = "de"
	rep, err := a.Pull(ctx, []string{"Brand/A.docx"}, PullMode{Theirs: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.docx"); r.Side != "Brand/A (meine).docx" {
		t.Fatalf("%+v", r)
	}
	if read(t, a, "Brand/A.docx") != "human" || read(t, a, "Brand/A (meine).docx") != "agent" {
		t.Fatal("contents after --theirs")
	}
	write(t, a, "Brand/A.docx", "human+agent")
	prep, err := a.Push(ctx, []string{"Brand"}, true)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, prep.Results, "Brand/A.docx"); r.Result != "ok" {
		t.Fatalf("%+v", prep.Results)
	}
	if _, ok := f.Content("Brand/A (meine).docx"); ok {
		t.Fatal("mine file went out even with --new")
	}
}

// Review Focus 2: a human saves while the agent pulls.
func TestSaveDuringDownloadKeepsOldVersion(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "v1")
	f.BeforeDownloadReturns = func(string) { f.BeforeDownloadReturns = nil; f.Put("Brand/A.txt", "v2") }
	if _, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/A.txt", "agent on v1")
	rep, _ := a.Push(ctx, []string{"Brand/A.txt"}, false)
	if r := one(t, rep.Results, "Brand/A.txt"); r.Kind != errs.Changed {
		t.Fatalf("copy of v1 bytes pushed over v2: %+v", r)
	}
}

// Review Focus 4: two names that fall together locally.
func TestCaseCollision(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/Angebot.docx", "upper")
	f.Put("Brand/angebot.docx", "lower")
	rep, err := a.Pull(ctx, []string{"Brand"}, PullMode{})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/angebot.docx"); r.Kind != errs.InvalidName || r.Reason != "collision" {
		t.Fatalf("%+v", rep.Results)
	}
	if one(t, rep.Results, "Brand/Angebot.docx").Result != "ok" {
		t.Fatal("first by bytes not pulled")
	}
	// The same one again on the next pull.
	rep, _ = a.Pull(ctx, []string{"Brand"}, PullMode{})
	if one(t, rep.Results, "Brand/Angebot.docx").Result != "unchanged" {
		t.Fatalf("%+v", rep.Results)
	}
}

// Review Focus 5: lost reply on create.
func TestLostReplyIsAlreadyWritten(t *testing.T) {
	a, f := setup(t)
	f.Folder("Brand/Neu")
	write(t, a, "Brand/Neu/Notiz.txt", "hello")
	f.LoseNextReply = true
	rep, err := a.Push(ctx, []string{"Brand/Neu/Notiz.txt"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/Neu/Notiz.txt"); r.Kind != errs.OutcomeUnknown {
		t.Fatalf("%+v", r)
	}
	rep, err = a.Push(ctx, []string{"Brand/Neu/Notiz.txt"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/Neu/Notiz.txt"); r.Result != "already_written" {
		t.Fatalf("want already_written, got %+v", r)
	}
	rep, _ = a.Push(ctx, []string{"Brand/Neu/Notiz.txt"}, false)
	if r := one(t, rep.Results, "Brand/Neu/Notiz.txt"); r.Result != "unchanged" {
		t.Fatalf("%+v", r)
	}
}

// Review Focus 9 and 25: scratch files and unnamed new files stay out.
func TestFolderPushTakesOnlyModifiedCopies(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.docx", "v1")
	a.Pull(ctx, []string{"Brand"}, PullMode{})
	write(t, a, "Brand/A.docx", "v2")
	write(t, a, "Brand/~$A.docx", "lock")
	write(t, a, "Brand/.DS_Store", "x")
	write(t, a, "Brand/unpacked/word/document.xml", "<x/>")
	write(t, a, "Brand/convert.py", "print()")
	rep, err := a.Push(ctx, []string{"Brand"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Results) != 1 || rep.Results[0].Path != "Brand/A.docx" || rep.Results[0].Result != "ok" {
		t.Fatalf("%+v", rep.Results)
	}
	if rep.SkippedNew != 2 {
		t.Fatalf("skipped new = %d", rep.SkippedNew)
	}
	if len(f.Writes) != 1 {
		t.Fatalf("writes: %v", f.Writes)
	}
	// Named explicitly, a new file goes out.
	rep, _ = a.Push(ctx, []string{"Brand/convert.py"}, false)
	if one(t, rep.Results, "Brand/convert.py").Result != "ok" {
		t.Fatalf("%+v", rep.Results)
	}
}

// Review Focus 12: mv and mkdir never overwrite.
func TestMoveNeverOverwrites(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "a")
	f.Put("Brand/B.txt", "b")
	_, err := a.Move(ctx, "Brand/A.txt", "Brand/B.txt", false)
	if !errs.Is(err, errs.Exists) {
		t.Fatalf("want exists, got %v", err)
	}
	_, err = a.Move(ctx, "Brand/A.txt", "Brand/b.TXT", false)
	if !errs.Is(err, errs.InvalidName, "collision") {
		t.Fatalf("want collision, got %v", err)
	}
	if c, _ := f.Content("Brand/B.txt"); c != "b" {
		t.Fatal("target changed")
	}
	if _, err := a.Mkdir(ctx, "Brand", false); !errs.Is(err, errs.Exists) {
		t.Fatalf("mkdir existing: %v", err)
	}
	if _, err := a.Mkdir(ctx, "brand/x", true); err == nil {
		// "brand" folds onto "Brand": refused as a twin.
		t.Fatal("mkdir -p through a twin passed")
	}
}

// Review Focus 13: the source is the one the agent means.
func TestMoveAfterHumanRename(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "a")
	a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	f.HumanRename("Brand/A.txt", "Brand/A2.txt")
	_, err := a.Move(ctx, "Brand/A.txt", "Brand/C.txt", false)
	if !errs.Is(err, errs.Gone) {
		t.Fatalf("want gone, got %v", err)
	}
	if len(f.Writes) != 0 {
		t.Fatal(f.Writes)
	}
}

func TestMoveCarriesTheCopy(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "a")
	f.Folder("Brand/Archiv")
	a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	write(t, a, "Brand/A.txt", "edited")
	res, err := a.Move(ctx, "Brand/A.txt", "Brand/Archiv/", false)
	if err != nil {
		t.Fatal(err)
	}
	if res.To != "Brand/Archiv/A.txt" || !res.CopyMoved || res.WebURL == "" {
		t.Fatalf("%+v", res)
	}
	if read(t, a, "Brand/Archiv/A.txt") != "edited" {
		t.Fatal("copy did not move")
	}
	rep, _ := a.Push(ctx, []string{"Brand/Archiv/A.txt"}, false)
	if one(t, rep.Results, "Brand/Archiv/A.txt").Result != "ok" {
		t.Fatalf("%+v", rep.Results)
	}
	if c, _ := f.Content("Brand/Archiv/A.txt"); c != "edited" {
		t.Fatal(c)
	}
}

// Review Focus 15: roots stay, folders wait for v0.2.0, no cross-root.
func TestMoveRefusals(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "a")
	f.Folder("Brand/Ordner")
	cases := map[string][2]string{
		"root":       {"Brand", "Marke"},
		"not_yet":    {"Brand/Ordner", "Brand/Ordner2"},
		"cross_root": {"Brand/A.txt", "Finance/A.txt"},
	}
	for reason, c := range cases {
		if _, err := a.Move(ctx, c[0], c[1], true); !errs.Is(err, errs.Refused, reason) {
			t.Errorf("%s: got %v", reason, err)
		}
	}
	a.Policy.AllowMove = false
	if _, err := a.Move(ctx, "Brand/A.txt", "Brand/B.txt", false); !errs.Is(err, errs.Refused, "move_disabled") {
		t.Fatal(err)
	}
}

// Review Focus 16: a local rename is refused, also with new inodes.
func TestLocalRename(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "content")
	a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	// Shell mv: copy bytes to a new name (a new inode), remove the old.
	write(t, a, "Brand/B.txt", "content")
	os.Remove(a.Store.Local("Brand/A.txt"))
	rep, _ := a.Push(ctx, []string{"Brand/B.txt"}, false)
	if r := one(t, rep.Results, "Brand/B.txt"); r.Reason != "local_rename" {
		t.Fatalf("%+v", r)
	}
	st, _ := a.Status(ctx, false, false)
	if st.MovedLocally != 1 || st.New != 0 {
		t.Fatalf("%+v", st)
	}
	if len(f.Writes) != 0 {
		t.Fatal(f.Writes)
	}
}

func TestDeletedCopyAndForeignFileAreNotARename(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "one")
	a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	os.Remove(a.Store.Local("Brand/A.txt"))
	write(t, a, "Brand/B.txt", "other")
	rep, _ := a.Push(ctx, []string{"Brand/B.txt"}, false)
	if one(t, rep.Results, "Brand/B.txt").Result != "ok" {
		t.Fatalf("%+v", rep.Results)
	}
}

// Review Focus 26: copies budget, dry run, drop.
func TestBudgetDryRunDrop(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "0123456789")
	f.Put("Brand/B.txt", "0123456789")
	a.Policy.MaxCopiesBytes = 15
	rep, err := a.Pull(ctx, []string{"Brand"}, PullMode{DryRun: true})
	if err != nil || rep.Files != 2 || rep.Bytes != 20 {
		t.Fatalf("%+v %v", rep, err)
	}
	if _, err := os.Stat(a.Store.Local("Brand/A.txt")); err == nil {
		t.Fatal("dry run loaded")
	}
	_, err = a.Pull(ctx, []string{"Brand"}, PullMode{})
	if !errs.Is(err, errs.Refused, "copies_budget") {
		t.Fatalf("want copies_budget, got %v", err)
	}
	if _, err := os.Stat(a.Store.Local("Brand/A.txt")); err == nil {
		t.Fatal("over budget loaded something")
	}
	a.Policy.MaxCopiesBytes = 0
	a.Pull(ctx, []string{"Brand"}, PullMode{})
	write(t, a, "Brand/B.txt", "changed")
	write(t, a, "Brand/new.txt", "new")
	drep, err := a.Drop(ctx, []string{"Brand"})
	if err != nil {
		t.Fatal(err)
	}
	if one(t, drep.Results, "Brand/A.txt").Result != "ok" ||
		one(t, drep.Results, "Brand/B.txt").Reason != "modified_copy" ||
		one(t, drep.Results, "Brand/new.txt").Reason != "modified_copy" {
		t.Fatalf("%+v", drep.Results)
	}
	if read(t, a, "Brand/B.txt") != "changed" {
		t.Fatal("drop removed a modified copy")
	}
}

// Review Focus 29 (part): no room, nothing left behind.
func TestNoLocalRoom(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "x")
	a.FreeBytes = func(string) (int64, error) { return 10, nil }
	_, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	if !errs.Is(err, errs.NoLocalRoom) {
		t.Fatal(err)
	}
	if _, err := os.Stat(a.Store.Local("Brand/A.txt")); err == nil {
		t.Fatal("file left")
	}
	if rec, _, _ := a.Store.Get("Brand/A.txt"); rec != nil {
		t.Fatal("state left")
	}
}

func TestLockedAndReadOnly(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.docx", "v1")
	a.Pull(ctx, []string{"Brand/A.docx"}, PullMode{})
	write(t, a, "Brand/A.docx", "v2")
	f.SetEditing("Brand/A.docx", "editing")
	rep, _ := a.Push(ctx, []string{"Brand/A.docx"}, false)
	if r := one(t, rep.Results, "Brand/A.docx"); r.Kind != errs.Locked || r.Reason != "editing" {
		t.Fatalf("%+v", r)
	}
	a.Policy.ReadOnly = true
	if _, err := a.Push(ctx, []string{"Brand"}, false); !errs.Is(err, errs.Refused, "read_only") {
		t.Fatal(err)
	}
}

func TestPushIntoMissingFolder(t *testing.T) {
	a, f := setup(t)
	write(t, a, "Brand/Neu/A.txt", "x")
	rep, _ := a.Push(ctx, []string{"Brand/Neu/A.txt"}, false)
	if one(t, rep.Results, "Brand/Neu/A.txt").Kind != errs.NoFolder {
		t.Fatalf("%+v", rep.Results)
	}
	if _, err := a.Mkdir(ctx, "Brand/Neu", false); err != nil {
		t.Fatal(err)
	}
	rep, _ = a.Push(ctx, []string{"Brand/Neu/A.txt"}, false)
	if one(t, rep.Results, "Brand/Neu/A.txt").Result != "ok" {
		t.Fatalf("%+v", rep.Results)
	}
	_ = f
}

func TestStatusAndInfo(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "a")
	f.Put("Brand/B.txt", "b")
	a.Pull(ctx, []string{"Brand"}, PullMode{})
	write(t, a, "Brand/A.txt", "a2")
	write(t, a, "Brand/C.txt", "c")
	f.Put("Brand/B.txt", "b2")
	st, err := a.Status(ctx, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Modified != 1 || st.New != 1 || *st.Behind != 1 || st.Connection != "connected" {
		t.Fatalf("%+v", st)
	}
	in, err := a.Info(ctx, "Brand/B.txt")
	if err != nil || in.Copy != "behind" || in.CheckedAt == nil || in.WebURL == "" {
		t.Fatalf("%+v %v", in, err)
	}
}

// A person saves between a write and a later read: a reply without a
// version must not make their save the base.
func TestWriteWithoutVersionKeepsBase(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/A.txt", "agent")
	f.NoVersionInReply = true
	rep, err := a.Push(ctx, []string{"Brand/A.txt"}, false)
	if err != nil || one(t, rep.Results, "Brand/A.txt").Result != "ok" {
		t.Fatalf("push: %v %+v", err, rep)
	}
	f.NoVersionInReply = false
	f.Put("Brand/A.txt", "human")
	write(t, a, "Brand/A.txt", "agent 2")
	rep, err = a.Push(ctx, []string{"Brand/A.txt"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.txt"); r.Kind != errs.Changed {
		t.Fatalf("want changed, got %+v", r)
	}
	if c, _ := f.Content("Brand/A.txt"); c != "human" {
		t.Fatalf("human save lost: %q", c)
	}
}

// A same-size edit that keeps the mtime is still seen before pull replaces
// the copy.
func TestPullHashesBeforeReplacing(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "aaaa")
	if _, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	l := a.Store.Local("Brand/A.txt")
	fi, _ := os.Stat(l)
	os.WriteFile(l, []byte("bbbb"), 0o644)
	os.Chtimes(l, fi.ModTime(), fi.ModTime())
	f.Put("Brand/A.txt", "cccc")
	rep, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.txt"); r.Kind != errs.Changed {
		t.Fatalf("want changed, got %+v", r)
	}
	if read(t, a, "Brand/A.txt") != "bbbb" {
		t.Fatal("local edit replaced")
	}
}

// A file that appears locally while its download runs is never replaced.
func TestNewLocalFileDuringPullIsKept(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "remote")
	f.BeforeDownloadReturns = func(string) {
		os.MkdirAll(filepath.Dir(a.Store.Local("Brand/A.txt")), 0o755)
		os.WriteFile(a.Store.Local("Brand/A.txt"), []byte("mine"), 0o644)
	}
	rep, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.txt"); r.Kind != errs.Exists {
		t.Fatalf("want exists, got %+v", r)
	}
	if read(t, a, "Brand/A.txt") != "mine" {
		t.Fatal("local file replaced")
	}
}

// A copy edited while its new version downloads stays.
func TestEditDuringPullIsKept(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	f.Put("Brand/A.txt", "v2")
	f.BeforeDownloadReturns = func(string) { write(t, a, "Brand/A.txt", "agent") }
	rep, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.txt"); r.Kind != errs.Changed {
		t.Fatalf("want changed, got %+v", r)
	}
	if read(t, a, "Brand/A.txt") != "agent" {
		t.Fatal("edit replaced")
	}
}

// Side files: an edited storage-side file and the agent's own version
// survive a folder drop; a second --side waits for the first to go.
func TestSideFilesSurviveFolderDrop(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "v1")
	f.Put("Brand/B.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/A.txt", "agent A")
	write(t, a, "Brand/B.txt", "agent B")
	f.Put("Brand/A.txt", "human A")
	f.Put("Brand/B.txt", "human B")
	if _, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{Side: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Pull(ctx, []string{"Brand/B.txt"}, PullMode{Theirs: true}); err != nil {
		t.Fatal(err)
	}
	// The agent merges into the side file by mistake.
	write(t, a, "Brand/A (remote).txt", "merged here")
	f.Put("Brand/A.txt", "human A2")
	rep, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{Side: true})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.txt"); r.Reason != "local_target_taken" {
		t.Fatalf("second --side: %+v", r)
	}
	drep, err := a.Drop(ctx, []string{"Brand"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Brand/A (remote).txt", "Brand/B (mine).txt"} {
		if r := one(t, drep.Results, p); r.Reason != "modified_copy" {
			t.Fatalf("%s: %+v", p, r)
		}
	}
	if read(t, a, "Brand/A (remote).txt") != "merged here" || read(t, a, "Brand/B (mine).txt") != "agent B" {
		t.Fatal("side file lost")
	}
	// Named explicitly, the agent's own version goes.
	drep, err = a.Drop(ctx, []string{"Brand/B (mine).txt"})
	if err != nil || one(t, drep.Results, "Brand/B (mine).txt").Result != "ok" {
		t.Fatalf("named drop: %v %+v", err, drep)
	}
}

// A real document whose name looks like a side file is a normal copy.
func TestSideLikeNameWithRecordIsACopy(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/Offer (remote).txt", "v1")
	f.Put("Brand/Offer.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/Offer (remote).txt", "edited")
	write(t, a, "Brand/Offer.txt", "edited too")
	rep, err := a.Push(ctx, []string{"Brand"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Brand/Offer (remote).txt", "Brand/Offer.txt"} {
		if r := one(t, rep.Results, p); r.Result != "ok" {
			t.Fatalf("%s: %+v", p, r)
		}
	}
}

// An NFD name from a Mac client becomes an NFC copy; push writes back to the
// storage's own spelling.
func TestNFDNameRoundTrip(t *testing.T) {
	a, f := setup(t)
	nfd := "Brand/Offerte Müller.txt"
	nfc := "Brand/Offerte Müller.txt"
	f.PutRaw(nfd, "v1")
	rep, err := a.Pull(ctx, []string{"Brand"}, PullMode{})
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, nfc); r.Result != "ok" || r.RemotePath != nfd {
		t.Fatalf("pull: %+v", rep.Results)
	}
	write(t, a, nfc, "agent")
	prep, err := a.Push(ctx, []string{nfc}, false)
	if err != nil || one(t, prep.Results, nfc).Result != "ok" {
		t.Fatalf("push: %v %+v", err, prep)
	}
	if c, _ := f.Content(nfd); c != "agent" {
		t.Fatalf("written to the wrong name: %v", f.Paths())
	}
	if _, ok := f.Content(nfc); ok {
		t.Fatal("an NFC twin was created")
	}
	if _, err := a.Info(ctx, nfc); err != nil {
		t.Fatalf("info by NFC: %v", err)
	}
}

// status --local counts a conflict from the last push without the network.
func TestStatusRemembersConflicts(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "v1")
	f.Put("Brand/B.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/A.txt", "agent")
	write(t, a, "Brand/B.txt", "agent")
	f.Put("Brand/A.txt", "human")
	if _, err := a.Push(ctx, []string{"Brand/A.txt"}, false); err != nil {
		t.Fatal(err)
	}
	st, err := a.Status(ctx, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Conflicts != 1 || st.Modified != 1 {
		t.Fatalf("want 1 conflict and 1 modified, got %+v", st)
	}
	// Giving up: remove the file, drop the copy; the conflict is gone.
	os.Remove(a.Store.Local("Brand/A.txt"))
	if _, err := a.Drop(ctx, []string{"Brand/A.txt"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := a.Status(ctx, false, false); st.Conflicts != 0 {
		t.Fatalf("conflict stayed: %+v", st)
	}
}

// When the journal cannot be cleared up, commands on that path end with
// outcome_unknown and send nothing.
func TestUnclearedOpBlocksThePath(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/A.txt", "v1")
	if _, err := a.Pull(ctx, []string{"Brand/A.txt"}, PullMode{}); err != nil {
		t.Fatal(err)
	}
	write(t, a, "Brand/A.txt", "agent")
	f.Fail["Replace"] = errs.New(errs.OutcomeUnknown, "")
	if _, err := a.Push(ctx, []string{"Brand/A.txt"}, false); err != nil {
		t.Fatal(err)
	}
	f.Fail["Reconcile"] = errs.New(errs.Transport, "network")
	writes := len(f.Writes)
	rep, err := a.Push(ctx, []string{"Brand/A.txt"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/A.txt"); r.Kind != errs.OutcomeUnknown {
		t.Fatalf("want outcome_unknown, got %+v", r)
	}
	if len(f.Writes) != writes {
		t.Fatal("a write went out")
	}
}

// A new file next to a twin with another case is a collision.
func TestPushNewTwinIsCollision(t *testing.T) {
	a, f := setup(t)
	f.Put("Brand/offer.txt", "v1")
	write(t, a, "Brand/Offer.txt", "agent")
	rep, err := a.Push(ctx, []string{"Brand/Offer.txt"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if r := one(t, rep.Results, "Brand/Offer.txt"); r.Reason != "collision" {
		t.Fatalf("want collision, got %+v", r)
	}
}

// mv of a path that never existed is not_found, not gone.
func TestMoveMissingSourceIsNotFound(t *testing.T) {
	a, _ := setup(t)
	if _, err := a.Move(ctx, "Brand/Nope.txt", "Brand/X.txt", false); !errs.Is(err, errs.NotFound) {
		t.Fatalf("want not_found, got %v", err)
	}
}
