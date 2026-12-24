package machines

import (
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func ownHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

// Only a later term changes the hub: with the same one, two machines say they are the hub and none replaced the other (D53).
func TestOnlyALaterMandateIsKept(t *testing.T) {
	ownHome(t)
	for _, c := range []struct {
		term  int
		id    string
		saved bool
		hub   string
	}{{2, idA, true, idA}, {2, idB, false, idA}, {1, idB, false, idA}, {3, idB, true, idB}} {
		saved, err := KeepMandate(Mandate{Term: c.term, Hub: Machine{ID: c.id}})
		known, kerr := KnownMandate()
		if saved != c.saved || err != nil || kerr != nil || known.Hub.ID != c.hub {
			t.Errorf("term %d of %s: saved %v %v, the hub is %s %v", c.term, c.id, saved, err, known.Hub.ID, kerr)
		}
	}
}

// A term out of range would leave no later one for the next change of hub.
func TestAMandateOutOfRangeIsRefused(t *testing.T) {
	ownHome(t)
	hub := Machine{ID: idA, Name: "ana@PC", Reserve: reserveAt("192.0.2.1", "")}
	for term, valid := range map[int]bool{-1: false, 0: false, 1: true, maxTerm - 1: true, maxTerm: false} {
		if got := (Mandate{Term: term, Hub: hub}).Valid(); got != valid {
			t.Errorf("Valid of term %d: %v", term, got)
		}
	}
	for _, term := range []int{-1, 0, maxTerm} {
		if saved, err := KeepMandate(Mandate{Term: term, Hub: hub}); saved || err == nil {
			t.Errorf("term %d was kept", term)
		}
	}
}

// A machine never sends an edge to itself: the edge would come back for good.
func TestElsewhereIsNeverThisMachine(t *testing.T) {
	ownHome(t)
	self, err := LocalID()
	if err != nil {
		t.Fatal(err)
	}
	edge := config.Default()
	edge.Role = config.RoleEdge
	for term, id := range []string{idA, self} {
		m := Mandate{Term: term + 1, Hub: Machine{ID: id, Name: "ana@PC", Reserve: reserveAt("192.0.2.1", "")}}
		if saved, err := KeepMandate(m); !saved || err != nil {
			t.Fatal(saved, err)
		}
		if _, ok := Elsewhere(edge); ok != (id != self) {
			t.Errorf("the hub is %s and this is %s: elsewhere %v", id, self, ok)
		}
	}
}
