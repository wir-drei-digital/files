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
	Revision int64     `json:"revision,omitempty"`
	Since    time.Time `json:"since,omitempty"`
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

// Effective is the state as a caller sees it: in proxy mode a stop recorded
// under an older revision is lifted.
func Effective(s *copies.Store, proxy bool, now time.Time) State {
	c := Load(s, now)
	if c.State == Stopped && proxy {
		if r, ok := ReadRevision(s); ok && r.Revision > c.Revision {
			return State{State: Connected}
		}
	}
	return c
}
