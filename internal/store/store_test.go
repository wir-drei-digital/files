//go:build !proxyonly

package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// forbidden fails the test on any keychain access.
type forbidden struct{ t *testing.T }

func (f forbidden) Get(string, string) (string, error) {
	f.t.Fatal("keychain touched")
	return "", nil
}
func (f forbidden) Set(string, string, string) error { f.t.Fatal("keychain touched"); return nil }
func (f forbidden) Delete(string, string) error      { f.t.Fatal("keychain touched"); return nil }

var cache = bytes.Repeat([]byte(`{"AccessToken":{},"RefreshToken":{}}`), 300) // ~11 KB, like a real one

func TestEncryptDecrypt(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 32)
	ct, err := Encrypt(key, cache, []byte("aad"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("RefreshToken")) || !bytes.HasPrefix(ct, magic) {
		t.Fatal("ciphertext must not contain the plaintext and must carry the magic")
	}
	pt, err := Decrypt(key, ct, []byte("aad"))
	if err != nil || !bytes.Equal(pt, cache) {
		t.Fatal("round trip")
	}
	wrong := bytes.Repeat([]byte{8}, 32)
	if _, err := Decrypt(wrong, ct, []byte("aad")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong key: %v", err)
	}
	if _, err := Decrypt(key, ct, []byte("other")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("wrong aad: %v", err)
	}
	ct[len(ct)-1] ^= 1
	if _, err := Decrypt(key, ct, []byte("aad")); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tampered: %v", err)
	}
	if _, err := Decrypt(key, []byte("{}"), nil); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("plain file: %v", err)
	}
}

func checkMode(t *testing.T, p string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	di, _ := os.Stat(filepath.Dir(p))
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes %v / %v", fi.Mode().Perm(), di.Mode().Perm())
	}
}

func TestFileStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	s, err := Open(StorageFile, dir, "work", forbidden{t})
	if err != nil {
		t.Fatal(err)
	}
	if b, err := s.Load(); b != nil || err != nil {
		t.Fatal("empty store")
	}
	if err := s.Save(cache); err != nil {
		t.Fatal(err)
	}
	checkMode(t, s.Location())
	b, _ := s.Load()
	if !bytes.Equal(b, cache) || s.Kind() != StorageFile {
		t.Fatal("round trip")
	}
	if err := Purge(dir, "work", forbidden{t}); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.Load(); b != nil {
		t.Fatal("purged")
	}
}

func TestKeychainStore(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	kc := &MemKeychain{}
	s, err := Open(StorageKeychain, dir, "work", kc)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(cache); err != nil {
		t.Fatal(err)
	}
	checkMode(t, s.Location())
	if kc.Len() != 1 {
		t.Fatal("one key in the keychain")
	}
	raw, _ := os.ReadFile(s.Location())
	if bytes.Contains(raw, []byte("RefreshToken")) {
		t.Fatal("the file must be encrypted")
	}
	b, err := s.Load()
	if err != nil || !bytes.Equal(b, cache) {
		t.Fatalf("round trip %v", err)
	}

	// Without its key the cache is unreadable, and says so.
	kc2 := &MemKeychain{}
	s2, _ := Open(StorageAuto, dir, "work", kc2)
	if s2.Kind() != StorageKeychain {
		t.Fatal("auto keeps an existing encrypted cache")
	}
	if _, err := s2.Load(); !errors.Is(err, ErrKeyMissing) {
		t.Fatalf("missing key: %v", err)
	}

	// Another config directory gets its own key.
	other := filepath.Join(t.TempDir(), "tokens")
	s3, _ := Open(StorageKeychain, other, "work", kc)
	s3.Save(cache)
	if kc.Len() != 2 {
		t.Fatal("keys are per directory")
	}

	if err := Purge(dir, "work", kc); err != nil {
		t.Fatal(err)
	}
	if kc.Len() != 1 {
		t.Fatal("purge removes the key")
	}
	if _, err := os.Stat(s.Location()); !os.IsNotExist(err) {
		t.Fatal("purge removes the file")
	}
}

func TestAutoSelection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	s, _ := Open(StorageAuto, dir, "a", &MemKeychain{})
	if s.Kind() != StorageKeychain {
		t.Fatal("reachable keychain wins")
	}
	s, _ = Open(StorageAuto, dir, "b", &MemKeychain{Broken: true})
	if s.Kind() != StorageFile {
		t.Fatal("unreachable keychain falls back to file")
	}
	s.Save(cache)
	s, _ = Open(StorageAuto, dir, "b", forbidden{t})
	if s.Kind() != StorageFile {
		t.Fatal("an existing plain cache keeps its kind without asking the keychain")
	}
	if _, err := Open(StorageKeychain, dir, "c", &MemKeychain{Broken: true}); !errors.Is(err, ErrKeychainUnusable) {
		t.Fatalf("explicit keychain unreachable: %v", err)
	}
	if _, err := Open("cloud", dir, "c", nil); !errors.Is(err, ErrUnknownStorage) {
		t.Fatal("unknown kind")
	}
}

func TestDescribeNeverTouchesKeychain(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	if k, loc, found := Describe(StorageAuto, dir, "w"); k != StorageAuto || loc != "" || found {
		t.Fatal("nothing stored, auto")
	}
	if k, _, found := Describe(StorageFile, dir, "w"); k != StorageFile || found {
		t.Fatal("nothing stored, file")
	}
	kc := &MemKeychain{}
	s, _ := Open(StorageKeychain, dir, "w", kc)
	s.Save(cache)
	if k, loc, found := Describe(StorageAuto, dir, "w"); k != StorageKeychain || loc != s.Location() || !found {
		t.Fatal("encrypted cache found by its file")
	}
}

// A keychain that answers reads but refuses writes (a locked keychain over
// SSH): auto falls back to a file and says so.
func TestAutoFallsBackWhenKeychainRefusesWrites(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokens")
	kc := &MemKeychain{ReadOnly: true}
	s, err := Open(StorageAuto, dir, "work", kc)
	if err != nil {
		t.Fatal(err)
	}
	fb, ok := s.(interface{ FellBack() bool })
	if s.Kind() != StorageFile || !ok || !fb.FellBack() {
		t.Fatalf("kind %s, fell back %v", s.Kind(), ok && fb.FellBack())
	}
	if err := s.Save(cache); err != nil {
		t.Fatal(err)
	}
	if kc.Len() != 0 {
		t.Fatal("the probe must leave nothing behind")
	}
	s2, _ := Open(StorageAuto, filepath.Join(t.TempDir(), "tokens"), "work", &MemKeychain{})
	if s2.Kind() != StorageKeychain {
		t.Fatal("a writable keychain is used")
	}
	if fb, ok := s2.(interface{ FellBack() bool }); ok && fb.FellBack() {
		t.Fatal("no fallback")
	}
}
