package mirrorcmd

import (
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
)

func TestSyncSelectionRefusesMultipleBranchesAndOriginConflicts(t *testing.T) {
	r := newRig(t)
	current := config.MirrorRepo{Name: "app", URL: "https://origin.test/app.git", Branches: []string{"development"}}
	if err := register(r.env.Config, []config.MirrorRepo{current}); err != nil {
		t.Fatal(err)
	}
	multiple := current
	multiple.Branches = []string{"development", "other"}
	if _, err := SyncSelection(t.Context(), r.env, []config.MirrorRepo{multiple}); err == nil || !strings.Contains(err.Error(), "exactly one selected branch") {
		t.Fatalf("multiple branches returned %v", err)
	}
	conflict := current
	conflict.URL = "https://other.test/app.git"
	if _, err := SyncSelection(t.Context(), r.env, []config.MirrorRepo{conflict}); err == nil || !strings.Contains(err.Error(), current.URL) {
		t.Fatalf("conflicting origin returned %v", err)
	}
	saved, err := config.Load()
	if err != nil || len(saved.Mirror.Repos) != 1 || saved.Mirror.Repos[0].URL != current.URL {
		t.Fatalf("validation changed mirror settings %+v: %v", saved, err)
	}
	if len(r.gitArgs) != 0 {
		t.Fatalf("validation invoked Git: %v", r.gitArgs)
	}
}
