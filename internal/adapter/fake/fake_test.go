package fake

import (
	"testing"

	"github.com/wir-drei-digital/files/internal/adapter/conformance"
)

type human struct{ f *Fake }

func (h human) Put(p, d string)        { h.f.Put(p, d) }
func (h human) Folder(p string)        { h.f.Folder(p) }
func (h human) Rename(src, dst string) { h.f.HumanRename(src, dst) }

func TestConformance(t *testing.T) {
	conformance.Run(t, func(t *testing.T) conformance.Env {
		f := New()
		f.Folder("t")
		return conformance.Env{
			Adapter: f, Human: human{f}, Root: "t",
			LoseNextReply: func() { f.LoseNextReply = true },
			Edit:          func(p string) { f.SetEditing(p, "editing") },
		}
	})
}
