package lockfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAcquireRelease(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "x.lock")
	release, err := Acquire(context.Background(), p, time.Second, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal("lock file must exist while held")
	}
	release()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("release removes the lock file")
	}
}

func TestContentionTimesOut(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	release, _ := Acquire(context.Background(), p, time.Second, time.Minute, nil)
	defer release()
	_, err := Acquire(context.Background(), p, 120*time.Millisecond, time.Minute, nil)
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("want timeout, got %v", err)
	}
}

func TestStaleTakeover(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	os.WriteFile(p, []byte("99999"), 0o600)
	old := time.Now().Add(-2 * time.Minute)
	os.Chtimes(p, old, old)
	release, err := Acquire(context.Background(), p, time.Second, time.Minute, nil)
	if err != nil {
		t.Fatalf("stale lock must be taken over: %v", err)
	}
	release()
}

func TestCancelEndsWait(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	release, _ := Acquire(context.Background(), p, time.Second, time.Minute, nil)
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	start := time.Now()
	_, err := Acquire(ctx, p, time.Minute, time.Hour, nil)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %v after %s", err, time.Since(start))
	}
}

// Many goroutines contending: at most one holder at any time.
func TestMutualExclusion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	var holders, maxHolders int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := Acquire(context.Background(), p, 10*time.Second, time.Minute, func(d time.Duration) { time.Sleep(time.Millisecond) })
			if err != nil {
				t.Error(err)
				return
			}
			n := atomic.AddInt32(&holders, 1)
			for {
				m := atomic.LoadInt32(&maxHolders)
				if n <= m || atomic.CompareAndSwapInt32(&maxHolders, m, n) {
					break
				}
			}
			time.Sleep(2 * time.Millisecond)
			atomic.AddInt32(&holders, -1)
			release()
		}()
	}
	wg.Wait()
	if maxHolders != 1 {
		t.Fatalf("max concurrent holders %d", maxHolders)
	}
}

// Release only removes the lock while it is still ours.
func TestReleaseOnlyOwnLock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.lock")
	release, _ := Acquire(context.Background(), p, time.Second, time.Minute, nil)
	os.WriteFile(p, []byte("1 someone-else"), 0o600) // taken over meanwhile
	release()
	if b, err := os.ReadFile(p); err != nil || string(b) != "1 someone-else" {
		t.Fatal("release removed someone else's lock")
	}
}

// Many waiters on one stale lock: exactly one holder at a time.
func TestConcurrentStaleTakeover(t *testing.T) {
	for round := range 20 {
		p := filepath.Join(t.TempDir(), "x.lock")
		os.WriteFile(p, []byte("99999 dead"), 0o600)
		old := time.Now().Add(-2 * time.Minute)
		os.Chtimes(p, old, old)
		var holders, maxHolders int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				release, err := Acquire(context.Background(), p, 10*time.Second, time.Minute, func(time.Duration) { time.Sleep(time.Millisecond) })
				if err != nil {
					t.Error(err)
					return
				}
				n := atomic.AddInt32(&holders, 1)
				for {
					m := atomic.LoadInt32(&maxHolders)
					if n <= m || atomic.CompareAndSwapInt32(&maxHolders, m, n) {
						break
					}
				}
				time.Sleep(time.Millisecond)
				atomic.AddInt32(&holders, -1)
				release()
			}()
		}
		close(start)
		wg.Wait()
		if maxHolders != 1 {
			t.Fatalf("round %d: %d concurrent holders", round, maxHolders)
		}
		entries, _ := os.ReadDir(filepath.Dir(p))
		if len(entries) != 0 {
			t.Fatalf("round %d: left behind %v", round, entries)
		}
	}
}

// The heartbeat keeps a long holder fresh; a holder that lost the lock to a
// takeover sees it.
func TestHoldHeartbeatAndTakeover(t *testing.T) {
	path := filepath.Join(t.TempDir(), "account.lock")
	l, err := Hold(context.Background(), path, time.Second, 200*time.Millisecond, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if _, err := Acquire(context.Background(), path, 50*time.Millisecond, 200*time.Millisecond, nil); err == nil {
		t.Fatal("a fresh holder was taken over")
	}
	if !l.Held() {
		t.Fatal("holder lost its lock")
	}
	// Simulate a suspended holder: someone else now owns the file.
	os.WriteFile(path, []byte("1 other"), 0o600)
	if l.Held() {
		t.Fatal("Held true after takeover")
	}
	l.Release()
	if b, _ := os.ReadFile(path); string(b) != "1 other" {
		t.Fatal("release removed someone else's lock")
	}
}
