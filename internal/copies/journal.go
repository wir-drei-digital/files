package copies

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strings"

	"github.com/wir-drei-digital/files/internal/adapter"
)

// NewOpID returns a random journal id.
func NewOpID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Begin writes op to the journal before it is sent.
func (s *Store) Begin(op adapter.Op) error {
	op.Account = s.owner()
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	return WriteAtomic(s.Meta("ops", op.ID+".json"), s.Meta("tmp"), b)
}

// End removes op from the journal.
func (s *Store) End(op adapter.Op) error {
	err := os.Remove(s.Meta("ops", op.ID+".json"))
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

// Pending returns the ops still in the journal, oldest first. An op of
// another account stays there untouched: only that account can settle it.
func (s *Store) Pending() ([]adapter.Op, error) {
	ents, err := os.ReadDir(s.Meta("ops"))
	if err != nil {
		return nil, err
	}
	var out []adapter.Op
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(s.Meta("ops", e.Name()))
		if err != nil {
			return nil, err
		}
		var op adapter.Op
		if json.Unmarshal(b, &op) == nil && s.Owns(op.Account) {
			out = append(out, op)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Started.Before(out[j].Started) })
	return out, nil
}
