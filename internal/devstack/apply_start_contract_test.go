package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStartRunsAndRemembersInitializationJobs(t *testing.T) {
	e := fixture(t)
	effective := saveModel(t, e, "effective-a", fixtureModel)
	item := Planned{Name: "api", Kind: "job", Compose: "sample"}
	var calls int
	var removed string
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "stop") {
			return nil, nil
		}
		if slices.Equal(args[:3], []string{"docker", "rm", "-f"}) { // what a cancelled up left
			removed = args[3]
			return nil, nil
		}
		calls++
		if removed == "" || !slices.Contains(args, removed) || !slices.Contains(args, "run") || !slices.Contains(args, "--rm") || !slices.Contains(args, "--no-deps") || !slices.Contains(args, "api") {
			t.Fatalf("initialization compose args = %q", args)
		}
		return nil, nil
	}
	s := State{Jobs: map[string]string{}, Builds: map[string]string{}}
	if err := e.start(t.Context(), item, &s, false, effective); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Jobs[item.Name] == "" {
		t.Fatalf("job run count=%d state=%+v", calls, s.Jobs)
	}
	if _, err := os.Stat(filepath.Join(e.Work, "state.json")); err != nil {
		t.Fatalf("job state was not saved: %v", err)
	}

	if err := e.start(t.Context(), item, &s, false, effective); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("unchanged job ran again; calls=%d", calls)
	}
}

func TestStartReportsInitializationJobFailureWithComponent(t *testing.T) {
	e := fixture(t)
	want := errors.New("migration failed")
	e.Run = func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return nil, want
	}
	err := e.start(t.Context(), Planned{Name: "api", Kind: "job", Compose: "sample"}, &State{Jobs: map[string]string{}}, false, saveModel(t, e, "effective-a", fixtureModel))
	var component *componentError
	if !errors.Is(err, want) || !errors.As(err, &component) || component.name != "api" || !strings.Contains(err.Error(), "initialization job failed") {
		t.Fatalf("job failure = %v", err)
	}
}
