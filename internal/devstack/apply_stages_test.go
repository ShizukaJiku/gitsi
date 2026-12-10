package devstack

import (
	"context"
	"io"
	"slices"
	"strings"
	"testing"
)

func TestValidateStageBlocksBeforeAnythingStarts(t *testing.T) {
	e := fixture(t)
	api := e.Manifest.Components["api"]
	api.Required = []string{"DATABASE_TOKEN"}
	e.Manifest.Components["api"] = api
	p, err := e.Resolve(t.Context(), []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.validate(t.Context(), &p, nil, e, State{}); err != nil {
		t.Fatalf("an empty selection has nothing to validate: %v", err)
	}
	if err := e.validate(t.Context(), &p, []string{"api"}, e, State{}); err == nil || !strings.Contains(err.Error(), "DATABASE_TOKEN") {
		t.Fatalf("missing value should fail validation, got %v", err)
	}
}

func TestPrepareStageSkipsEmptySelection(t *testing.T) {
	e := fixture(t)
	p, err := e.Resolve(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.prepare(t.Context(), &p, nil, e, &State{}); err != nil {
		t.Fatal(err)
	}
}

func TestRolloutStartsInfrastructureBeforeServices(t *testing.T) {
	e := fixture(t)
	var started []string
	run := e.Run
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "--wait") {
			started = append(started, args[len(args)-1])
		}
		return run(ctx, dir, env, in, args...)
	}
	s, err := e.Apply(t.Context(), []string{"api"}, false)
	if err != nil || s.Applied == nil {
		t.Fatalf("apply: %#v, %v", s, err)
	}
	if !slices.Equal(started, []string{"db", "api"}) {
		t.Fatalf("start order = %v", started)
	}
}
