package conn

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/wir-drei-digital/files/internal/copies"
)

func store(t *testing.T) *copies.Store {
	t.Helper()
	s, err := copies.Open(t.TempDir(), "acct")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func revision(t *testing.T, s *copies.Store, r Revision) {
	t.Helper()
	b, _ := json.Marshal(r)
	if err := os.WriteFile(s.Meta("revision"), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func TestRaiseKeepsTheStrongerState(t *testing.T) {
	s := store(t)
	Raise(s, State{State: Stopped}, now)
	for _, weaker := range []State{
		{State: Lockout, Until: now.Add(time.Hour)},
		{State: Throttle, Until: now.Add(time.Hour)},
		{State: NotConnected},
		{State: Connecting, Until: now.Add(time.Minute)},
	} {
		if got := Raise(s, weaker, now); got.State != Stopped {
			t.Fatalf("%s replaced the stop", weaker.State)
		}
	}
	s = store(t)
	Raise(s, State{State: Throttle, Until: now.Add(time.Hour)}, now)
	if got := Raise(s, State{State: Throttle, Until: now.Add(time.Second)}, now); !got.Until.Equal(now.Add(time.Hour)) {
		t.Fatal("a shorter throttle replaced a longer one")
	}
	if got := Raise(s, State{State: Lockout, Until: now.Add(time.Minute)}, now); got.State != Lockout {
		t.Fatal("a lockout did not replace a throttle")
	}
}

func TestConnectingEndsWithItsWindow(t *testing.T) {
	s := store(t)
	Save(s, State{State: Connecting, Until: now.Add(time.Minute)})
	if Load(s, now).State != Connecting {
		t.Fatal("connecting not kept within the window")
	}
	if Load(s, now.Add(2*time.Minute)).State != Connected {
		t.Fatal("connecting kept after the window")
	}
}

func TestNewConnectionLiftsAfterTheWindow(t *testing.T) {
	s := store(t)
	Save(s, State{State: Stopped, Revision: 2, ConnectionID: "a"})
	revision(t, s, Revision{Revision: 3, ConnectionID: "a", ConnectedAt: now.Add(-time.Minute)})
	if st := Effective(s, true, now); st.State != Connecting {
		t.Fatalf("fresh revision: %s", st.State)
	}
	if st := Effective(s, true, now.Add(time.Minute)); st.State != Connected {
		t.Fatalf("after the window: %s", st.State)
	}
	if st := Effective(s, false, now.Add(time.Hour)); st.State != Stopped {
		t.Fatal("a revision lifted a stop in local mode")
	}
	// Another connection id counts even with a lower revision.
	revision(t, s, Revision{Revision: 1, ConnectionID: "b", ConnectedAt: now.Add(-time.Hour)})
	if st := Effective(s, true, now); st.State != Connected {
		t.Fatalf("new connection id: %s", st.State)
	}
	// The same connection does not lift.
	revision(t, s, Revision{Revision: 2, ConnectionID: "a", ConnectedAt: now.Add(-time.Hour)})
	if st := Effective(s, true, now); st.State != Stopped {
		t.Fatalf("same connection: %s", st.State)
	}
}

func TestNotConnectedLiftedByNewConnection(t *testing.T) {
	s := store(t)
	Save(s, State{State: NotConnected, Revision: 1})
	revision(t, s, Revision{Revision: 2, ConnectedAt: now})
	if st := Effective(s, true, now); st.State != Connected {
		t.Fatalf("got %s", st.State)
	}
}
