// Package names holds the rules for names: NFC on the way out, the folded
// key that state is indexed by, collisions on case-insensitive file systems,
// Windows reserved names and the built-in list of scratch files that push
// never takes along.
package names

import (
	"path"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var folder = cases.Fold()

// NFC returns p in Unicode NFC.
func NFC(p string) string { return norm.NFC.String(p) }

// Fold is the key two names share when a case-insensitive or normalising
// file system (APFS, NTFS) would treat them as one: NFC, then case folded.
func Fold(p string) string { return norm.NFC.String(folder.String(norm.NFC.String(p))) }

// Clean turns a user-given remote path into the canonical form: slash
// separated, relative to the account root, no leading or trailing slash, NFC.
// It returns ok=false for paths that escape the root or are not UTF-8.
func Clean(p string) (string, bool) {
	if !utf8.ValidString(p) {
		return "", false
	}
	p = strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", false
		}
	}
	c := path.Clean("/" + p)
	c = strings.TrimPrefix(c, "/")
	if c == "." {
		c = ""
	}
	return NFC(c), true
}

// Join joins remote path segments.
func Join(elem ...string) string {
	c, _ := Clean(path.Join(elem...))
	return c
}

// Dir and Base on remote paths.
func Dir(p string) string {
	d := path.Dir(p)
	if d == "." || d == "/" {
		return ""
	}
	return d
}

func Base(p string) string { return path.Base(p) }

var windowsReserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// Reserved reports a segment that cannot exist on Windows: reserved device
// names (with any extension), a trailing dot or space, or a character
// Windows forbids.
func Reserved(seg string) bool {
	if seg == "" {
		return true
	}
	stem := seg
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	if windowsReserved[strings.ToUpper(strings.TrimSpace(stem))] {
		return true
	}
	if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
		return true
	}
	if strings.ContainsAny(seg, `<>:"|?*`) {
		return true
	}
	for _, r := range seg {
		if r < 0x20 {
			return true
		}
	}
	return false
}

// Unsafe reports a segment that could lead outside the copies root or that
// no file system takes: empty, "." or "..", a backslash, a control character.
// Such a remote name is never written locally.
func Unsafe(seg string) bool {
	if seg == "" || seg == "." || seg == ".." || strings.ContainsRune(seg, '\\') {
		return true
	}
	for _, r := range seg {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Scratch reports a file name that push never takes along: office lock
// files, editor swap files, OS metadata.
func Scratch(name string) bool {
	switch {
	case strings.HasPrefix(name, "~$"),
		strings.HasPrefix(name, ".~lock.") && strings.HasSuffix(name, "#"),
		strings.HasSuffix(strings.ToLower(name), ".tmp"),
		name == ".DS_Store", name == "Thumbs.db", name == "desktop.ini",
		strings.HasPrefix(name, "._"),
		strings.HasSuffix(name, ".swp"):
		return true
	}
	return false
}

// Hidden reports a dot name; push takes it only when named explicitly.
func Hidden(name string) bool { return strings.HasPrefix(name, ".") }

// Side returns the name of a side file next to p: "<stem> (<label>)<ext>".
func Side(p, label string) string {
	dir, base := Dir(p), Base(p)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" { // ".bashrc"
		stem, ext = base, ""
	}
	return Join(dir, stem+" ("+label+")"+ext)
}

// SideLabels are every label side files carry, in both languages, so a side
// file written under one language is still recognised under the other.
var SideLabels = []string{"remote", "Ablage", "mine", "meine"}

// IsSide reports whether p looks like a side file of any label.
func IsSide(p string) bool {
	base := Base(p)
	stem := strings.TrimSuffix(base, path.Ext(base))
	for _, l := range SideLabels {
		if strings.HasSuffix(stem, " ("+l+")") || strings.HasSuffix(base, " ("+l+")") {
			return true
		}
	}
	return false
}

// SideOwner returns the copy a side-named file belongs to and its label.
func SideOwner(p string) (owner, label string, ok bool) {
	dir, base := Dir(p), Base(p)
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	for _, l := range SideLabels {
		suffix := " (" + l + ")"
		switch {
		case strings.HasSuffix(stem, suffix):
			return Join(dir, strings.TrimSuffix(stem, suffix)+ext), l, true
		case strings.HasSuffix(base, suffix):
			return Join(dir, strings.TrimSuffix(base, suffix)), l, true
		}
	}
	return "", "", false
}

// StorageSide reports a label of a side file that holds the storage's
// version (remote, Ablage), as opposed to the agent's own (mine, meine).
func StorageSide(label string) bool { return label == "remote" || label == "Ablage" }

// StorageSides lists the storage-side names next to p, in both languages.
func StorageSides(p string) []string { return []string{Side(p, "remote"), Side(p, "Ablage")} }

// Collisions groups the names in a listing that would fall together on a
// case-insensitive or normalising file system. Every group in the result
// has two or more entries, sorted by bytes.
func Collisions(list []string) map[string][]string {
	by := map[string][]string{}
	for _, n := range list {
		k := Fold(n)
		by[k] = append(by[k], n)
	}
	out := map[string][]string{}
	for k, v := range by {
		if len(v) > 1 {
			sortStrings(v)
			out[k] = v
		}
	}
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
