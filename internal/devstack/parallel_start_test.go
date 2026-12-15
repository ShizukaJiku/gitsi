package devstack

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
)

func parallelItems() []Planned {
	return []Planned{
		{Name: "api", Kind: "service", Compose: "sample/api", Requires: []string{"db"}},
		{Name: "worker", Kind: "service", Compose: "sample/worker", Requires: []string{"api"}},
		{Name: "unrelated", Kind: "service", Compose: "sample/unrelated", Requires: []string{"worker"}},
	}
}

// With parallel, a required service is not waited for unless starts_after says so, and at most that many start at once.
func TestParallelStartOnlyWaitsForStartsAfter(t *testing.T) {
	e := fixture(t)
	e.Manifest.Parallel = 2
	last := e.Manifest.Components["unrelated"]
	last.StartsAfter = []string{"worker"}
	e.Manifest.Components["unrelated"] = last
	var mu sync.Mutex
	var started []string
	together := make(chan struct{})
	var waiting int
	e.Run = func(ctx context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if !slices.Contains(args, "up") {
			return nil, nil
		}
		name := args[len(args)-1]
		mu.Lock()
		started = append(started, name)
		if name != "unrelated" {
			if waiting++; waiting == 2 {
				close(together)
			}
		}
		mu.Unlock()
		if name != "unrelated" {
			select {
			case <-together: // api and worker are in flight at the same time although worker requires api
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return nil, nil
	}
	if err := e.startWaves(t.Context(), parallelItems(), map[string]bool{"db": true}, &State{}, false, func(Planned) string { return "" }); err != nil {
		t.Fatal(err)
	}
	if len(started) != 3 || started[2] != "unrelated" {
		t.Fatalf("started = %v, want unrelated after worker", started)
	}
}

func TestParallelStartReportsEveryFailureWhenKeeping(t *testing.T) {
	e := fixture(t)
	e.Manifest.Parallel = 1
	e.KeepOnFailure = true
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "up") && args[len(args)-1] != "unrelated" {
			return nil, errors.New("boom " + args[len(args)-1])
		}
		return nil, nil
	}
	err := e.startWaves(t.Context(), parallelItems(), map[string]bool{"db": true}, &State{}, false, func(Planned) string { return "" })
	if err == nil || !strings.Contains(err.Error(), "boom api") || !strings.Contains(err.Error(), "boom worker") {
		t.Fatalf("failures = %v", err)
	}
}
