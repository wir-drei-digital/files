// Package lockfile is a cross-process lock built on O_CREATE|O_EXCL, the one
// primitive that is atomic on every platform we ship without cgo.
//
// It guards the token cache's read-refresh-write cycle (refresh tokens
// rotate, so two processes refreshing at once can log each other out) and the
// refs index.
//
// Every holder writes a random nonce into the lock file. Release removes the
// file only while it still carries that nonce, and a stale lock is taken over
// by renaming it to a name unique to the taker, so two waiters can never both
// remove it and both end up holding the lock.
package lockfile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// ErrTimeout is returned when the lock is still held after the wait.
var ErrTimeout = errors.New("lock still held")

func newNonce() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// contention reports whether an O_EXCL create failed because someone else
// holds the lock. Windows reports a file that is being deleted as access
// denied, so ErrPermission counts there, and only there.
func contention(err error) bool {
	return errors.Is(err, fs.ErrExist) || (runtime.GOOS == "windows" && errors.Is(err, fs.ErrPermission))
}

// Acquire takes the lock at path. A lock file older than stale is treated as
// abandoned by a crashed process and taken over. wait bounds how long to try;
// ctx cuts the wait short and its error is returned as-is, so Ctrl-C is not
// ignored during contention. sleep is the poll pause (nil = time.Sleep).
//
// stale must exceed the longest time a holder keeps the lock, or a waiter
// steals it mid-cycle.
func Acquire(ctx context.Context, path string, wait, stale time.Duration, sleep func(time.Duration)) (release func(), err error) {
	if sleep == nil {
		sleep = time.Sleep
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	nonce := newNonce()
	content := fmt.Sprintf("%d %s", os.Getpid(), nonce)
	deadline := time.Now().Add(wait)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.WriteString(content)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				os.Remove(path)
				return nil, errors.Join(werr, cerr)
			}
			return func() { releaseIfOurs(path, content) }, nil
		}
		if !contention(err) {
			return nil, err
		}
		if fi, sErr := os.Stat(path); sErr == nil && time.Since(fi.ModTime()) > stale {
			takeOver(path, nonce, stale)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: %s", ErrTimeout, path)
		}
		sleep(50 * time.Millisecond)
	}
}

// Lock is a lock held for a long command. A heartbeat touches the file while
// it is held, so a long holder never looks stale; Held tells whether the lock
// still carries the holder's nonce (a holder that was suspended past the
// stale time may have lost it to a takeover).
type Lock struct {
	path, content string
	stop          chan struct{}
	done          chan struct{}
}

// Hold takes the lock like Acquire and keeps it fresh every beat until
// Release.
func Hold(ctx context.Context, path string, wait, stale, beat time.Duration) (*Lock, error) {
	release, err := Acquire(ctx, path, wait, stale, nil)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		release()
		return nil, err
	}
	l := &Lock{path: path, content: string(b), stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(l.done)
		t := time.NewTicker(beat)
		defer t.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-t.C:
				if l.Held() {
					now := time.Now()
					os.Chtimes(path, now, now)
				}
			}
		}
	}()
	return l, nil
}

// Held reports whether the lock file still carries this holder's nonce.
func (l *Lock) Held() bool {
	b, err := os.ReadFile(l.path)
	return err == nil && string(b) == l.content
}

// Release stops the heartbeat and removes the lock if it is still ours.
func (l *Lock) Release() {
	close(l.stop)
	<-l.done
	releaseIfOurs(l.path, l.content)
}

// releaseIfOurs removes the lock only while it still carries our content.
// If it was taken over after we went stale, it is no longer ours to remove.
func releaseIfOurs(path, content string) {
	if b, err := os.ReadFile(path); err == nil && string(b) == content {
		os.Remove(path)
	}
}

// takeOver removes a stale lock. Takeovers are serialised through a second
// lock file (path + ".takeover"), held only for the moment it takes to look
// and remove. Under it the taker checks again that the lock is stale and
// renames it to a name unique to the taker before deleting it. While the
// stale file exists nobody can create a new lock, and no second taker runs
// at the same time, so what is renamed is the stale file and never a live
// lock another waiter created a moment earlier.
//
// A holder that outlives stale can still lose its lock this way; the timing
// invariant on the caller (holders release well before stale) rules that out.
func takeOver(path, nonce string, stale time.Duration) {
	guard := path + ".takeover"
	g, err := os.OpenFile(guard, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		// Another takeover is running, or one crashed holding the guard,
		// which is only ever held for microseconds.
		if fi, sErr := os.Stat(guard); sErr == nil && time.Since(fi.ModTime()) > stale {
			os.Remove(guard)
		}
		return
	}
	g.Close()
	defer os.Remove(guard)

	fi, err := os.Stat(path)
	if err != nil || time.Since(fi.ModTime()) <= stale {
		return // gone, or a fresh lock by now
	}
	moved := path + ".stale." + nonce
	if os.Rename(path, moved) == nil {
		os.Remove(moved)
	}
}
