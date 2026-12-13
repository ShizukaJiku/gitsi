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

func TestApplyStopsBeforePlanningWhenWorkspaceCannotBeRead(t *testing.T) {
	t.Run("lock failure", func(t *testing.T) {
		parent := t.TempDir()
		blocker := filepath.Join(parent, "workspace-file")
		if err := os.WriteFile(blocker, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		e := fixture(t)
		e.Work = filepath.Join(blocker, "work")
		if _, err := e.Apply(t.Context(), []string{"api"}, false); err == nil {
			t.Fatal("Apply ignored an unavailable workspace lock")
		}
	})

	t.Run("state read failure", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(e.Work, "state.json"), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Apply(t.Context(), []string{"api"}, false); err == nil || !strings.Contains(err.Error(), "read project state") {
			t.Fatalf("Apply state error = %v", err)
		}
	})
}

func TestApplyRecordsComposeResolutionFailureAtPlanStage(t *testing.T) {
	e := fixture(t)
	want := errors.New("Compose config unavailable")
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if slices.Contains(args, "config") {
			return nil, want
		}
		return nil, nil
	}
	s, err := e.Apply(t.Context(), []string{"api"}, false)
	if !errors.Is(err, want) {
		t.Fatalf("Apply error = %v, want wrapped resolution failure", err)
	}
	if s.Stage != "plan" || !strings.Contains(s.Failure, want.Error()) {
		t.Fatalf("failed plan was not recorded: stage=%q failure=%q", s.Stage, s.Failure)
	}
	loaded, err := e.Status()
	if err != nil || loaded.Stage != "plan" || !strings.Contains(loaded.Failure, want.Error()) {
		t.Fatalf("saved failed plan state = %+v, %v", loaded, err)
	}
}
