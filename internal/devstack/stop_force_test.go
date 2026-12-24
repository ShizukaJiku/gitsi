package devstack

import (
	"slices"
	"strings"
	"testing"
)

func names(s State) (out []string) {
	for _, c := range s.Applied.Components {
		out = append(out, c.Name)
	}
	slices.Sort(out)
	return out
}

// Stopping a service together with what only it needs leaves nothing out: the service comes back whole.
func TestForceRecordsOnlyWhatSomethingRunningNeeds(t *testing.T) {
	e := fixture(t)
	if _, err := e.Apply(t.Context(), []string{"worker", "unrelated"}, false); err != nil {
		t.Fatal(err)
	}
	e.Force = true
	state, err := e.Stop(t.Context(), []string{"worker", "db", "api"}) // api never ran
	if err != nil || !slices.Equal(names(state), []string{"unrelated"}) || len(state.Without) != 0 || !slices.Equal(state.Off, []string{"worker"}) {
		t.Fatalf("runs=%v without=%v off=%v err=%v", names(state), state.Without, state.Off, err)
	}
	e.Force = false
	if state, err = e.Apply(t.Context(), []string{"worker"}, false); err != nil || !slices.Equal(names(state), []string{"db", "unrelated", "worker"}) {
		t.Fatalf("runs=%v err=%v", names(state), err)
	}
}

func TestForceStoppedStaysOutOnlyInItsEnvironmentAndUntilAsked(t *testing.T) {
	e := fixture(t)
	s := State{Without: []string{"db"}, Applied: &Plan{Environment: "local", Requested: []string{"worker"}}}
	if got := e.LeaveOut(s, []string{"worker"}).Without; !slices.Equal(got, []string{"db"}) {
		t.Fatalf("left out: %v", got)
	}
	kept := s
	kept.Kept, kept.Pending = true, &Plan{Environment: "local", Requested: []string{"db", "worker"}}
	if got := e.LeaveOut(kept, nil).Without; len(got) != 0 {
		t.Fatalf("a kept up that named it goes on with it: %v", got)
	}
	e.Env = "dev"
	if got := e.LeaveOut(s, []string{"worker"}).Without; len(got) != 0 {
		t.Fatalf("nothing was stopped in dev: %v", got)
	}
}

func TestForceStoppedDependencyIsNotWaitedForInParallel(t *testing.T) {
	e := fixture(t)
	worker := e.Manifest.Components["worker"]
	worker.StartsAfter = []string{"db"}
	e.Manifest.Components["worker"], e.Manifest.Parallel = worker, 4
	if _, err := e.Apply(t.Context(), []string{"worker"}, false); err != nil {
		t.Fatal(err)
	}
	e.Force = true
	if _, err := e.Stop(t.Context(), []string{"db"}); err != nil {
		t.Fatal(err)
	}
	if state, err := e.Apply(t.Context(), []string{"worker"}, false); err != nil || !slices.Equal(names(state), []string{"worker"}) {
		t.Fatalf("runs=%v err=%v", names(state), err)
	}
	item := []Planned{{Name: "worker", Kind: "service", Compose: "sample/worker"}} // db is not in Requires: it was left out
	if err := e.startWaves(t.Context(), item, map[string]bool{}, &State{}, false, func(Planned) string { return "" }); err != nil {
		t.Fatal(err)
	}
}

func TestForceRefusesTheRoutingProxyWhileItsDestinationsStay(t *testing.T) {
	e := fixture(t)
	worker := e.Manifest.Components["worker"]
	worker.Requires = []string{"unrelated"}
	e.Manifest.Components["worker"] = worker
	e.Manifest.Routing = &Routing{Proxy: "db", Address: "gw", Routes: map[string]Route{"unrelated": {Listen: 18080, Local: "unrelated:80"}}}
	e.Manifest.Environments["local"] = Environment{Targets: map[string]Target{"unrelated": {Port: 19121}}}
	applied, err := e.Resolve(t.Context(), []string{"worker"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.save(&State{Applied: &applied, Source: e.Source}); err != nil {
		t.Fatal(err)
	}
	e.Force = true
	if _, err := e.Stop(t.Context(), []string{"db"}); err == nil || !strings.Contains(err.Error(), "destinations it routes stay") {
		t.Fatalf("err = %v", err)
	}
	if s, err := e.Status(); err != nil || len(s.Off) != 0 || len(s.Without) != 0 || s.Pending != nil {
		t.Fatalf("nothing changed: %+v %v", s, err)
	}
}

// What another hub brought is about its own environment: a stop here neither uses it nor loses what it records.
func TestStopIgnoresWhatWasBroughtForAnotherEnvironment(t *testing.T) {
	e := fixture(t)
	if _, err := e.Apply(t.Context(), []string{"worker", "unrelated"}, false); err != nil {
		t.Fatal(err)
	}
	if err := BringPlan(e.Work, &Plan{Environment: "dev", Off: []string{"api"}, Without: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	state, err := e.Stop(t.Context(), []string{"unrelated"})
	if err != nil || !slices.Equal(names(state), []string{"db", "worker"}) || !slices.Equal(state.Off, []string{"unrelated"}) || len(state.Without) != 0 {
		t.Fatalf("runs=%v without=%v off=%v err=%v", names(state), state.Without, state.Off, err)
	}
}
