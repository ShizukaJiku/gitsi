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
	if err := os.MkdirAll(e.Work, 0o700); err != nil {
		t.Fatal(err)
	}
	item := Planned{Name: "api", Kind: "job", Compose: "sample"}
	var calls int
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		calls++
		if !slices.Contains(args, "run") || !slices.Contains(args, "--rm") || !slices.Contains(args, "--no-deps") || !slices.Contains(args, "api") {
			t.Fatalf("initialization compose args = %q", args)
		}
		return nil, nil
	}
	s := State{Jobs: map[string]string{}, Builds: map[string]string{}}
	if err := e.start(t.Context(), item, &s, false, ""); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || s.Jobs[item.Name] == "" {
		t.Fatalf("job run count=%d state=%+v", calls, s.Jobs)
	}
	if _, err := os.Stat(filepath.Join(e.Work, "state.json")); err != nil {
		t.Fatalf("job state was not saved: %v", err)
	}

	key := fingerprint([]any{e.Env, e.Source, item, s.Builds[item.Name]})
	s.Jobs[item.Name] = key
	if err := e.start(t.Context(), item, &s, false, ""); err != nil {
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
	err := e.start(t.Context(), Planned{Name: "api", Kind: "job", Compose: "sample"}, &State{Jobs: map[string]string{}}, false, "")
	var component *componentError
	if !errors.Is(err, want) || !errors.As(err, &component) || component.name != "api" || !strings.Contains(err.Error(), "initialization job failed") {
		t.Fatalf("job failure = %v", err)
	}
}
