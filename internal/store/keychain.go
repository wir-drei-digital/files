//go:build !proxyonly

package store

import (
	"errors"
	"sync"

	"github.com/zalando/go-keyring"
)

// OSKeychain is the real keychain: macOS Keychain, Windows Credential
// Manager or the Secret Service on Linux, through a pure-Go library.
type OSKeychain struct{}

func mapErr(err error) error {
	if errors.Is(err, keyring.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

func (OSKeychain) Get(service, user string) (string, error) {
	v, err := keyring.Get(service, user)
	return v, mapErr(err)
}

func (OSKeychain) Set(service, user, secret string) error {
	return mapErr(keyring.Set(service, user, secret))
}

func (OSKeychain) Delete(service, user string) error {
	return mapErr(keyring.Delete(service, user))
}

// MemKeychain is an in-memory keychain for tests. Broken makes every call
// fail as if no keychain were reachable; ReadOnly lets reads succeed and
// writes fail, like a locked keychain over SSH.
type MemKeychain struct {
	mu       sync.Mutex
	items    map[string]string
	Broken   bool
	ReadOnly bool
}

var errBroken = errors.New("keychain unavailable")

func (m *MemKeychain) Get(service, user string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Broken {
		return "", errBroken
	}
	v, ok := m.items[service+"\x00"+user]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (m *MemKeychain) Set(service, user, secret string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Broken || m.ReadOnly {
		return errBroken
	}
	if m.items == nil {
		m.items = map[string]string{}
	}
	m.items[service+"\x00"+user] = secret
	return nil
}

func (m *MemKeychain) Delete(service, user string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Broken {
		return errBroken
	}
	k := service + "\x00" + user
	if _, ok := m.items[k]; !ok {
		return ErrNotFound
	}
	delete(m.items, k)
	return nil
}

// Len returns the number of stored items.
func (m *MemKeychain) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}
