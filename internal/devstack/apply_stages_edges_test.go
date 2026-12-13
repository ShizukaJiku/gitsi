package devstack

import (
	"context"
	"strings"
	"testing"
)

func TestValidateStopsAtEarlyGuards(t *testing.T) {
	t.Run("held service changed", func(t *testing.T) {
		e := fixture(t)
		old := fixture(t)
		prior := &Plan{
			Environment: "local",
			Components:  []Planned{{Name: "api", Kind: "service", Image: "fixture/api"}},
			Services:    map[string]ServiceVersion{"api": {Hold: true}},
		}
		next := &Plan{Environment: "local", Components: []Planned{{Name: "api", Kind: "service", Image: "changed"}}}
		err := e.validate(context.Background(), next, []string{"api"}, old, State{Applied: prior})
		if err == nil || !strings.Contains(err.Error(), "new manifest changes a held service") {
			t.Fatalf("validate error = %v, want held service guard", err)
		}
	})

	t.Run("private environment unavailable", func(t *testing.T) {
		e := fixture(t)
		e.Env = "missing"
		err := e.validate(context.Background(), &Plan{}, []string{"api"}, e, State{})
		if err == nil || !strings.Contains(err.Error(), `unknown environment "missing"`) {
			t.Fatalf("validate error = %v, want unknown environment", err)
		}
	})

	t.Run("empty selection", func(t *testing.T) {
		e := fixture(t)
		if err := e.validate(context.Background(), &Plan{}, nil, e, State{}); err != nil {
			t.Fatalf("validate empty selection: %v", err)
		}
	})
}

func TestPrepareSkipsEmptySelection(t *testing.T) {
	e := fixture(t)
	if err := e.prepare(context.Background(), &Plan{}, nil, e, &State{}); err != nil {
		t.Fatalf("prepare empty selection: %v", err)
	}
}
