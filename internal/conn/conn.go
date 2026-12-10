// Package conn keeps the remembered state of an account's connection in
// .files/connection.json (a stop after 401, a lockout or throttle with its
// end) and reads the connection revision a platform writes to
// .files/revision in proxy mode.
package conn

import (
	"encoding/json"
	"os"
	"time"

	"github.com/wir-drei-digital/files/internal/copies"
)

// States.
const (
	Connected         = "connected"
	NotConnected      = "not_connected"
	Connecting        = "connecting"
	ReconnectRequired = "reconnect_required"
	Stopped           = "stopped"
	Lockout           = "lockout"
	Throttle          = "throttle"
)

// State is the content of connection.json.
type State struct {
	State string    `json:"state"`
	Until time.Time `json:"until,omitempty"`
	// Revision is the connection revision a stop was recorded under; a
	// newer revision lifts it (proxy mode).
	Revision int64 `json:"revision,omitempty"`
	// ConnectionID is the platform's id of the connection the state was
	// recorded under; a different id lifts a stop like a newer revision.
	ConnectionID string    `json:"connection_id,omitempty"`
	Since        time.Time `json:"since,omitempty"`
}

// ConnectingWindow after connected_at: the proxy may not hold the new
// credential yet, so a 401 is "connecting" and a stop is not lifted.
var ConnectingWindow = 120 * time.Second

// rank orders states by how much they hold back: a weaker state never
// replaces a stronger one that is still in force.
func rank(state string) int {
	switch state {
	case Stopped:
		return 4
	case Lockout:
		return 3
	case Throttle:
		return 2
	case Connected, "":
		return 0
	}
	return 1
}

// Blocks reports whether no authenticated request may go out.
func (s State) Blocks() bool {
	return s.State == Stopped || s.State == Lockout || s.State == Throttle
}

// Load reads the remembered state. A missing or unreadable file, or a state
// whose Until has passed, is connected.
func Load(s *copies.Store, now time.Time) State {
	b, err := os.ReadFile(s.Meta("connection.json"))
	if err != nil {
		return State{State: Connected}
	}
	var c State
	if json.Unmarshal(b, &c) != nil || c.State == "" {
		return State{State: Connected}
	}
	if !c.Until.IsZero() && now.After(c.Until) {
		return State{State: Connected}
	}
	return c
}

// Raise remembers c unless a stronger state is in force; for the same state
// the later Until wins. It returns the state now in force.
func Raise(s *copies.Store, c State, now time.Time) State {
	cur := Load(s, now)
	if rank(cur.State) > rank(c.State) {
		return cur
	}
	if cur.State == c.State && !cur.Until.IsZero() && cur.Until.After(c.Until) {
		return cur
	}
	_ = Save(s, c)
	return c
}

// Save remembers the state; connected removes the file.
func Save(s *copies.Store, c State) error {
	if c.State == "" || c.State == Connected {
		err := os.Remove(s.Meta("connection.json"))
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return copies.WriteAtomic(s.Meta("connection.json"), s.Meta("tmp"), b)
}

// Revision is what the platform writes per connection.
type Revision struct {
	Revision     int64     `json:"revision"`
	ConnectedAt  time.Time `json:"connected_at"`
	ConnectionID string    `json:"connection_id,omitempty"`
}

// ReadRevision reads .files/revision; ok is false when there is none.
func ReadRevision(s *copies.Store) (Revision, bool) {
	b, err := os.ReadFile(s.Meta("revision"))
	if err != nil {
		return Revision{}, false
	}
	var r Revision
	if json.Unmarshal(b, &r) != nil {
		return Revision{}, false
	}
	return r, true
}

// Newer reports whether r is a newer connection than the one c was
// recorded under: a higher revision or another connection id.
func Newer(c State, r Revision) bool {
	return r.Revision > c.Revision || (r.ConnectionID != "" && r.ConnectionID != c.ConnectionID)
}

// Effective is the state as a caller sees it. In proxy mode a stop or a
// missing connection recorded under an older connection is lifted by a
// newer one, once its connected_at lies ConnectingWindow back; before that
// the account is connecting.
func Effective(s *copies.Store, proxy bool, now time.Time) State {
	c := Load(s, now)
	if proxy && (c.State == Stopped || c.State == NotConnected) {
		if r, ok := ReadRevision(s); ok && Newer(c, r) {
			if c.State == Stopped && now.Sub(r.ConnectedAt) < ConnectingWindow {
				return State{State: Connecting, Until: r.ConnectedAt.Add(ConnectingWindow), Revision: r.Revision, ConnectionID: r.ConnectionID}
			}
			return State{State: Connected}
		}
	}
	return c
}
