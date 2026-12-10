//go:build !proxyonly

// Package store keeps the credential of one account (an app password, a
// token, later an MSAL cache), either encrypted with a key held in the OS
// keychain or as a plain 0600 file. Adapted from m365-cli.
//
// An MSAL cache is 8 to 14 KB, while the pure-Go macOS keychain path accepts
// only about 3 KB per item. So the keychain holds a random 256-bit key and
// the secret itself lives AES-GCM-encrypted in a file.
package store

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// KeychainService is the service name of the keychain items.
const KeychainService = "files-cli"

// magic starts every encrypted credential file, so its kind is known without
// asking the keychain.
var magic = []byte("FILESEN1")

// Errors the caller maps to user-facing messages.
var (
	ErrNotFound         = errors.New("keychain item not found")
	ErrKeyMissing       = errors.New("the credential key is missing from the keychain")
	ErrDecrypt          = errors.New("the credential cannot be decrypted")
	ErrKeychainUnusable = errors.New("the OS keychain is not reachable")
	ErrUnknownStorage   = errors.New("unknown storage kind")
)

// Storage kinds.
const (
	StorageAuto     = "auto"
	StorageKeychain = "keychain"
	StorageFile     = "file"
)

// Keychain is the OS keychain seam. Get returns ErrNotFound for a missing
// item. Tests use MemKeychain; production uses OSKeychain.
type Keychain interface {
	Get(service, user string) (string, error)
	Set(service, user, secret string) error
	Delete(service, user string) error
}

// Store holds one account's credential.
type Store interface {
	// Load returns the credential, or nil when none is stored.
	Load() ([]byte, error)
	Save([]byte) error
	// Delete removes the credential and, for keychain storage, its key.
	Delete() error
	Kind() string
	Location() string
}

func plainPath(dir, account string) string { return filepath.Join(dir, account+".json") }
func encPath(dir, account string) string   { return filepath.Join(dir, account+".enc") }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Describe reports the kind and location of an account's credential without
// touching the keychain (for `auth status`). found is false when no credential
// file exists; kind is then the configured kind.
func Describe(kind, dir, account string) (actual, location string, found bool) {
	if p := encPath(dir, account); exists(p) {
		return StorageKeychain, p, true
	}
	if p := plainPath(dir, account); exists(p) {
		return StorageFile, p, true
	}
	switch kind {
	case StorageFile:
		return kind, plainPath(dir, account), false
	case StorageKeychain:
		return kind, encPath(dir, account), false
	}
	return StorageAuto, "", false
}

// Reachable reports whether the keychain answers at all.
func Reachable(kc Keychain) bool {
	if kc == nil {
		return false
	}
	_, err := kc.Get(KeychainService, "probe")
	return err == nil || errors.Is(err, ErrNotFound)
}

// Writable reports whether the keychain accepts a write: a locked keychain
// (for example over SSH) can answer reads and still refuse to store. The
// probe item is removed again.
func Writable(kc Keychain) bool {
	if !Reachable(kc) {
		return false
	}
	if err := kc.Set(KeychainService, "probe", "1"); err != nil {
		return false
	}
	_ = kc.Delete(KeychainService, "probe")
	return true
}

// Open returns the store for an account. kind is auto, keychain or file. With
// auto, an existing credential keeps its kind; otherwise the keychain is used when
// it accepts a write, else a plain file whose FellBack reports true so the
// caller can say so.
func Open(kind, dir, account string, kc Keychain) (Store, error) {
	switch kind {
	case StorageFile:
		return &fileStore{path: plainPath(dir, account)}, nil
	case StorageKeychain:
		if !Reachable(kc) {
			return nil, ErrKeychainUnusable
		}
		return newEncrypted(dir, account, kc), nil
	case StorageAuto, "":
		switch {
		case exists(encPath(dir, account)):
			return newEncrypted(dir, account, kc), nil
		case exists(plainPath(dir, account)):
			return &fileStore{path: plainPath(dir, account)}, nil
		case Writable(kc):
			return newEncrypted(dir, account, kc), nil
		default:
			return &fileStore{path: plainPath(dir, account), fallback: true}, nil
		}
	}
	return nil, ErrUnknownStorage
}

type fileStore struct {
	path     string
	fallback bool
}

// FellBack reports that auto storage chose this file because the keychain
// was not usable.
func (s *fileStore) FellBack() bool { return s.fallback }

func (s *fileStore) Kind() string     { return StorageFile }
func (s *fileStore) Location() string { return s.path }

func (s *fileStore) Load() ([]byte, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}

func (s *fileStore) Save(b []byte) error { return writePrivate(s.path, b) }

func (s *fileStore) Delete() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

type encryptedStore struct {
	path, account, user string
	kc                  Keychain
}

func newEncrypted(dir, account string, kc Keychain) *encryptedStore {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	// The keychain item is bound to the credential directory as well as the
	// account name, so two configurations (FILES_CONFIG_DIR) never share a key.
	sum := sha256.Sum256([]byte(abs))
	return &encryptedStore{
		path:    encPath(dir, account),
		account: account,
		user:    "credential-key/" + hex.EncodeToString(sum[:8]) + "/" + account,
		kc:      kc,
	}
}

func (s *encryptedStore) Kind() string     { return StorageKeychain }
func (s *encryptedStore) Location() string { return s.path }

func (s *encryptedStore) aad() []byte { return []byte("files-cli credential v1/" + s.account) }

func (s *encryptedStore) key(create bool) ([]byte, error) {
	v, err := s.kc.Get(KeychainService, s.user)
	if errors.Is(err, ErrNotFound) {
		if !create {
			return nil, ErrKeyMissing
		}
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			return nil, err
		}
		if err := s.kc.Set(KeychainService, s.user, base64.StdEncoding.EncodeToString(k)); err != nil {
			return nil, err
		}
		return k, nil
	}
	if err != nil {
		return nil, err
	}
	k, err := base64.StdEncoding.DecodeString(v)
	if err != nil || len(k) != 32 {
		return nil, ErrKeyMissing
	}
	return k, nil
}

func (s *encryptedStore) Load() ([]byte, error) {
	b, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	k, err := s.key(false)
	if err != nil {
		return nil, err
	}
	return Decrypt(k, b, s.aad())
}

func (s *encryptedStore) Save(b []byte) error {
	k, err := s.key(true)
	if err != nil {
		return err
	}
	ct, err := Encrypt(k, b, s.aad())
	if err != nil {
		return err
	}
	return writePrivate(s.path, ct)
}

func (s *encryptedStore) Delete() error {
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := s.kc.Delete(KeychainService, s.user); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// Encrypt seals plain with AES-256-GCM: magic, nonce, ciphertext.
func Encrypt(key, plain, aad []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte{}, magic...)
	out = append(out, nonce...)
	return gcm.Seal(out, nonce, plain, aad), nil
}

// Decrypt opens what Encrypt sealed. A wrong key, wrong aad or tampered
// data gives ErrDecrypt.
func Decrypt(key, data, aad []byte) ([]byte, error) {
	if !bytes.HasPrefix(data, magic) {
		return nil, ErrDecrypt
	}
	data = data[len(magic):]
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, ErrDecrypt
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, ErrDecrypt
	}
	if len(data) < gcm.NonceSize() {
		return nil, ErrDecrypt
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// Purge removes an account's credential in either kind. The keychain is only
// asked to delete the key when an encrypted credential existed, so file storage
// never touches the keychain. A key that cannot be deleted is harmless
// without its file, so keychain errors are ignored.
func Purge(dir, account string, kc Keychain) error {
	if err := (&fileStore{path: plainPath(dir, account)}).Delete(); err != nil {
		return err
	}
	if !exists(encPath(dir, account)) {
		return nil
	}
	if err := os.Remove(encPath(dir, account)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if kc != nil {
		_ = kc.Delete(KeychainService, newEncrypted(dir, account, kc).user)
	}
	return nil
}

// writePrivate writes b 0600 in a 0700 folder through a temp file.
func writePrivate(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cred-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
