package devstack

import (
	"slices"
	"testing"
)

func TestLeaveOffUntilItIsNamedAgain(t *testing.T) {
	e := Engine{Env: "local", Manifest: Manifest{Always: []string{"base"}}}
	s := State{Off: []string{"obs", "api"}, Applied: &Plan{Environment: "local"}}
	if on, off := (Engine{Env: "dev"}).LeaveOff(s, []string{"api", "web"}, nil); len(on) != 2 || off != nil {
		t.Fatalf("nothing was stopped in dev: on %v off %v", on, off)
	}
	for _, c := range []struct{ roots, named, on, off []string }{
		{[]string{"api", "obs", "web"}, nil, []string{"web"}, []string{"api", "obs"}},
		{[]string{"api", "obs", "web"}, []string{"obs"}, []string{"obs", "web"}, []string{"api"}},
		{[]string{"api", "obs"}, nil, []string{"api", "obs"}, nil},   // nothing else in it: it starts whole
		{[]string{"api", "base"}, nil, []string{"api", "base"}, nil}, // what every selection includes is not something else
		{nil, nil, nil, nil},
	} {
		if on, off := e.LeaveOff(s, c.roots, c.named); !slices.Equal(on, c.on) || !slices.Equal(off, c.off) {
			t.Errorf("%v named %v: on %v off %v", c.roots, c.named, on, off)
		}
	}
}

// What every selection includes is not named by --service: stopping one service must not stop it.
func TestNamedLeavesOutWhatEverySelectionIncludes(t *testing.T) {
	m := Manifest{Always: []string{"obs"}, Components: map[string]Component{"api": {}, "obs": {}}, Selections: map[string][]string{"web": {"api"}}}
	named, err := m.Named([]string{"web"})
	if err != nil || !slices.Equal(named, []string{"api"}) {
		t.Fatalf("%v %v", named, err)
	}
	if roots, err := m.Roots([]string{"web"}); err != nil || !slices.Equal(roots, []string{"api", "obs"}) {
		t.Fatalf("%v %v", roots, err)
	}
	if _, err := m.Named([]string{"none"}); err == nil {
		t.Fatal("an unknown name must be refused")
	}
}

func TestStateForgetsWhatWasOffWhenItStartsOrEverythingStops(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	s := State{Off: []string{"api", "obs"}, Applied: &Plan{Environment: e.Env}}
	if err := e.recordSelection(t.Context(), &s, &Plan{Environment: e.Env, Requested: []string{"api"}}, ""); err != nil || !slices.Equal(s.Off, []string{"obs"}) {
		t.Fatalf("%v %v", s.Off, err)
	}
	if err := e.recordSelection(t.Context(), &s, &Plan{Environment: "another", Requested: []string{"web"}}, ""); err != nil || len(s.Off) != 0 {
		t.Fatalf("another environment: %v %v", s.Off, err)
	}
	if err := e.recordSelection(t.Context(), &s, nil, ""); err != nil || len(s.Off) != 0 {
		t.Fatalf("%v %v", s.Off, err)
	}
}
