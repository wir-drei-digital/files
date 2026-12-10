package syncdir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFind(t *testing.T) {
	home, _ := filepath.EvalSymlinks(t.TempDir())
	mk := func(p string) string {
		full := filepath.Join(home, p)
		os.MkdirAll(full, 0o755)
		return full
	}
	plain := mk("Files/firma")
	if got := Find(plain, home); got != "" {
		t.Fatalf("plain folder flagged: %s", got)
	}
	cs := mk("Library/CloudStorage/OneDrive-Firma/x")
	if Find(cs, home) == "" {
		t.Fatal("CloudStorage not flagged")
	}
	if Find(filepath.Join(home, "OneDrive - Firma", "Files"), home) == "" {
		t.Fatal("OneDrive name not flagged")
	}
	nc := mk("Cloud")
	os.WriteFile(filepath.Join(nc, "._sync_abc123.db"), nil, 0o644)
	if Find(filepath.Join(nc, "Files", "firma"), home) != nc {
		t.Fatal("Nextcloud marker not flagged")
	}
	db := mk("Work")
	os.WriteFile(filepath.Join(db, ".dropbox"), nil, 0o644)
	if Find(filepath.Join(db, "a"), home) != db {
		t.Fatal("Dropbox marker not flagged")
	}
	// Through a link.
	link := filepath.Join(home, "link")
	if os.Symlink(nc, link) == nil {
		if Find(filepath.Join(link, "x"), home) == "" {
			t.Fatal("link into a synced folder not flagged")
		}
	}
}
