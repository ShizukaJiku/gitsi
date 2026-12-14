package devstack

import "testing"

func TestLegacyPendingRecognizesOnlyInterruptedRolloutStages(t *testing.T) {
	pending := &Plan{Requested: []string{"api"}}
	for _, stage := range []string{"infrastructure and jobs", "routes", "services", "stop retired services", "stop"} {
		t.Run(stage, func(t *testing.T) {
			got, source := (State{Pending: pending, PendingSource: "source", Stage: stage}).legacyPending()
			if got != pending || source != "source" {
				t.Fatalf("legacyPending() = %p, %q; want %p, source", got, source, pending)
			}
		})
	}
	for _, state := range []State{
		{Pending: pending, PendingSource: "source"},
		{Pending: pending, PendingSource: "source", Stage: "validate"},
		{Pending: pending, PendingSource: "source", Stage: "services", Restoration: "restoring"},
	} {
		if got, source := state.legacyPending(); got != nil || source != "" {
			t.Errorf("legacyPending(%+v) = %p, %q; want nil, empty", state, got, source)
		}
	}
	if got, source := (State{Stage: "routes", PendingSource: "source"}).legacyPending(); got != nil || source != "source" {
		t.Errorf("legacyPending without a pending plan = %p, %q; want nil, source", got, source)
	}
}
