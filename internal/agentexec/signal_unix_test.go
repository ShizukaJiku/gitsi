//go:build !windows

package agentexec

import (
	"context"
	"testing"
)

// A command that a signal ended has no exit code of its own: the caller gets 255, not a negative number.
func TestACommandEndedByASignalExits255(t *testing.T) {
	got := newRig(t).run(t, context.Background(), Request{Shell: "sh", Script: "kill -9 $$"})
	if got.end.Exit != 255 || got.end.Failure != "" {
		t.Fatalf("%+v", got)
	}
}
