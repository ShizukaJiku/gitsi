package devstack

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// What does not depend on each other starts together; what requires another, and a job, wait for what comes before.
func TestInfrastructureStartsTogetherInItsOrder(t *testing.T) {
	e := fixture(t)
	e.Manifest.Parallel = 4
	e.Manifest.Components = map[string]Component{}
	var items []Planned
	for _, name := range []string{"a", "b", "c"} {
		e.Manifest.Components[name] = Component{Group: "sample", Service: name}
		items = append(items, Planned{Name: name, Kind: "infra", Compose: "sample/" + name})
	}
	items[2].Requires = []string{"a"}
	var mu sync.Mutex
	started, ended := map[string]bool{}, map[string]bool{}
	both := make(chan struct{})
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		name := args[len(args)-1]
		if slices.Contains(args, "ps") {
			return nil, nil
		}
		if !strings.Contains(strings.Join(args, " "), " up ") {
			t.Errorf("unexpected command: %v", args)
			return nil, nil
		}
		mu.Lock()
		started[name] = true
		if name == "c" && (!ended["a"] || !ended["b"]) {
			t.Error("c started before what it requires")
		}
		if name != "c" && started["a"] && started["b"] {
			close(both)
		}
		mu.Unlock()
		select {
		case <-both:
		case <-time.After(10 * time.Second):
			t.Error("a and b did not start together")
		}
		mu.Lock()
		ended[name] = true
		mu.Unlock()
		return nil, nil
	}
	s := State{change: &transition{Touched: map[string]bool{}}}
	if err := e.startInfra(t.Context(), items, &s, func(Planned) bool { return false }, ""); err != nil {
		t.Fatal(err)
	}
	if len(ended) != 3 || len(s.change.Touched) != 3 {
		t.Fatalf("ended %v, touched %v", ended, s.change.Touched)
	}
}
