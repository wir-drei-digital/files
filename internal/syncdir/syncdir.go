// Package syncdir recognises, on a best-effort basis, folders a sync client
// (OneDrive, Dropbox, iCloud, Nextcloud, kDrive, Google Drive, Box,
// Synology, Seafile) keeps in sync. A copies folder inside one would make
// the client upload every scratch file and fight files over versions. The
// check is not complete; the README says so.
package syncdir

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// markers are files or folders a client leaves in the root of what it syncs.
var markers = []string{
	".sync_journal.db", ".owncloudsync.log", ".dropbox", ".dropbox.cache",
	".sync", ".SynologyWorkingDirectory", ".seafile-data", ".tmp.drivedownload",
	".kdrive", ".icloud",
}

// markerPrefixes match generated marker names (Nextcloud ._sync_*.db).
var markerPrefixes = []string{"._sync_", ".sync_"}

// nameHints are folder names that are synced by convention.
var nameHints = []string{"OneDrive", "Dropbox", "iCloud Drive", "Google Drive", "Box", "kDrive", "Nextcloud", "SynologyDrive", "Seafile"}

// Find returns the folder that marks path as synced, or "".
func Find(path, home string) string {
	p, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if real, err := evalExisting(p); err == nil {
		p = real
	}
	if home != "" {
		for _, special := range []string{
			filepath.Join(home, "Library", "CloudStorage"),
			filepath.Join(home, "Library", "Mobile Documents"),
		} {
			if inside(p, special) {
				return special
			}
		}
		if runtime.GOOS == "darwin" && iCloudDesktopDocuments(home) {
			for _, d := range []string{"Desktop", "Documents"} {
				if inside(p, filepath.Join(home, d)) {
					return filepath.Join(home, d)
				}
			}
		}
	}
	for dir := p; ; dir = filepath.Dir(dir) {
		base := filepath.Base(dir)
		for _, h := range nameHints {
			if base == h || strings.HasPrefix(base, h+" - ") || strings.HasPrefix(base, h+"-") {
				return dir
			}
		}
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				n := e.Name()
				for _, m := range markers {
					if n == m {
						return dir
					}
				}
				for _, m := range markerPrefixes {
					if strings.HasPrefix(n, m) && strings.HasSuffix(n, ".db") {
						return dir
					}
				}
				if n == "desktop.ini" && oneDriveIni(filepath.Join(dir, n)) {
					return dir
				}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
	}
}

func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// evalExisting resolves links on the longest existing prefix of p.
func evalExisting(p string) (string, error) {
	rest := ""
	for {
		if real, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(real, rest), nil
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", os.ErrNotExist
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

func oneDriveIni(path string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.Contains(strings.ToLower(string(b)), "onedrive")
}

// iCloudDesktopDocuments: with "Desktop & Documents" on, ~/Documents is a
// link into Mobile Documents (caught above) or carries a .icloud marker.
func iCloudDesktopDocuments(home string) bool {
	l, err := os.Readlink(filepath.Join(home, "Documents"))
	return err == nil && strings.Contains(l, "Mobile Documents")
}
