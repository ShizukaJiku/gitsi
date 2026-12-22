package devstack

import (
	"context"
	"errors"
	"io"
	"path/filepath"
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

// The tasks of a stage report at once: every message passes whole, one at a time, except the ones the stage leaves out.
func TestSerializeProgress(t *testing.T) {
	var got []string // not guarded: that is what serializeProgress is for
	e := Engine{Progress: func(message string) { got = append(got, message) }}
	e.serializeProgress(func(message string) bool { return strings.HasPrefix(message, "Starting ") })
	var tasks sync.WaitGroup
	for range 100 {
		tasks.Go(func() { e.report("Starting api"); e.report("ready") })
	}
	tasks.Wait()
	if len(got) != 100 || slices.Contains(got, "Starting api") {
		t.Fatalf("%d messages, want the 100 that are not left out: %q", len(got), got[:min(len(got), 5)])
	}
	quiet := Engine{}
	quiet.serializeProgress(nil)
	if quiet.Progress != nil {
		t.Fatal("without progress there is nothing to serialize")
	}
}

// A rendered model is the one Compose reads; without one it reads the project's files.
func TestComposeInReadsTheRenderedModel(t *testing.T) {
	e := fixture(t)
	c := e.Manifest.Components["api"]
	for _, effective := range []string{"", "rendered"} {
		var line string
		e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
			line = filepath.ToSlash(strings.Join(args, " "))
			return nil, nil
		}
		if _, err := e.composeIn(t.Context(), c, effective, "ps"); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(line, "/rendered/"+c.Group+".json"); got != (effective != "") || !strings.HasSuffix(line, " ps") {
			t.Errorf("effective %q: %s", effective, line)
		}
	}
}
