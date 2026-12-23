package watch

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
)

// A machine that is not the hub any more ends the session: the edge connects again, and is told where the hub is.
func TestTheSessionEndsWhenTheMachineIsNoLongerTheHub(t *testing.T) {
	w := newWorld(t)
	var beats atomic.Int32
	w.hubH.Beat = func() bool { return beats.Add(1) != 2 }
	w.run(t)
	waitFor(t, "the edge connects again", func() bool { return strings.Contains(w.out.String(), "no connection to the hub") && beats.Load() > 2 })
}

// The hub introduces its reserves on connect and when they change; a list it cannot read is not an empty one.
func TestTheHubIntroducesItsReserves(t *testing.T) {
	w := newWorld(t)
	w.client.Identity.ID = strings.Repeat("a", 32)
	pc := machines.Machine{ID: strings.Repeat("b", 32), Name: "ana@PC", Reserve: machines.Reserve{
		Reserve: config.Reserve{Host: "192.0.2.1", Port: 22}, User: "ana", HostKey: "SHA256:" + strings.Repeat("a", 43)}}
	var step atomic.Int32
	w.hubH.Reserves = func(but string) ([]machines.Machine, error) {
		if but != w.client.Identity.ID {
			t.Errorf("asked for %q", but)
		}
		switch step.Load() {
		case 0:
			return []machines.Machine{pc}, nil
		case 1:
			return nil, errors.New("in use")
		}
		return []machines.Machine{}, nil
	}
	got := make(chan int, 10)
	w.client.Reserves = func(list []machines.Machine) ([]string, error) {
		got <- len(list)
		return []string{"ana@PC \x1b changed"}, nil
	}
	w.run(t)
	if n := <-got; n != 1 {
		t.Fatalf("on connect: %d", n)
	}
	waitFor(t, "the user is told", func() bool { return strings.Contains(w.out.String(), "ana@PC ? changed") })
	step.Store(1)
	w.src.set(func(f *fakeSource) { f.jobs["aaaaaaaa"] = "0" })
	waitFor(t, "the session goes on", func() bool { return strings.Contains(w.out.String(), "job aaaaaaaa finished") })
	step.Store(2)
	if n := <-got; n != 0 {
		t.Fatalf("after removing it: %d", n)
	}
	if len(got) != 0 {
		t.Fatal("the same list was sent twice")
	}
}
