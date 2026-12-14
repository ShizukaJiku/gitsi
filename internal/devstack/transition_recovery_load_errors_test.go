package devstack

import (
	"strings"
	"testing"
)

func TestRecoverKeepsJournalWhenSelectionManifestCannotBeLoaded(t *testing.T) {
	for _, tc := range []struct {
		name          string
		appliedSource string
		pendingSource string
		wantSource    string
	}{
		{name: "applied", appliedSource: "missing-applied", wantSource: "missing-applied"},
		{name: "pending", pendingSource: "missing-pending", wantSource: "missing-pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := fixture(t)
			e.Manifest.Mode = "hub"
			plan := &Plan{Environment: "local"}
			state := State{
				Applied: plan, Source: tc.appliedSource,
				Pending: plan, PendingSource: tc.pendingSource,
				Stage: "prepare", change: &transition{Touched: map[string]bool{}},
			}
			if err := e.save(&state); err != nil {
				t.Fatal(err)
			}
			err := e.recover(t.Context(), &state)
			if err == nil || !strings.Contains(err.Error(), tc.wantSource) {
				t.Fatalf("recover error = %v, want source %q", err, tc.wantSource)
			}
			current, statusErr := e.Status()
			if statusErr != nil || current.change == nil || !strings.HasPrefix(current.Restoration, "failed:") {
				t.Fatalf("failed recovery did not keep its journal: state=%+v err=%v", current, statusErr)
			}
		})
	}
}
