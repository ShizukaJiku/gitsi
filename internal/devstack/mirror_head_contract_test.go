package devstack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMirrorHeadUsesAppliedMirrorAndReportsUnavailableBranch(t *testing.T) {
	e, _, commit, _ := patchFixture(t)
	e.Run = Exec
	effective := "effective-mirror-head"
	if err := os.MkdirAll(filepath.Join(e.Work, effective), 0o700); err != nil {
		t.Fatal(err)
	}
	plan := Plan{
		Project: e.Manifest.Project, Environment: e.Env,
		Components: []Planned{{Name: "api", Kind: "service", Repo: "app"}},
		Revisions:  map[string]string{"app": commit},
	}
	state := State{Applied: &plan, Source: e.Source, effective: effective}
	writeBaseline := func() {
		t.Helper()
		data, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.Work, effective, buildSourcesFile), data, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := e.save(&state); err != nil {
			t.Fatal(err)
		}
	}
	writeBaseline()

	branch, gotCommit, err := e.MirrorHead(t.Context(), "app")
	if err != nil || branch != "development" || gotCommit != commit {
		t.Fatalf("MirrorHead = %q %q %v; want development %q", branch, gotCommit, err, commit)
	}

	// The applied manifest controls the mirror ref, even if the caller's manifest differs.
	e.Manifest.Repositories["app"] = Repository{Branch: "not-synced"}
	writeBaseline()
	branch, gotCommit, err = e.MirrorHead(t.Context(), "app")
	if err == nil || branch != "" || gotCommit != "" || !strings.Contains(err.Error(), "sync the selection from the edge first") {
		t.Fatalf("missing applied mirror branch = %q %q %v", branch, gotCommit, err)
	}

	// MirrorHead requires an applied selection before reading any mirror state.
	state.Applied = nil
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.MirrorHead(context.Background(), "app"); err == nil || !strings.Contains(err.Error(), "apply the devstack") {
		t.Fatalf("MirrorHead without applied selection: %v", err)
	}
}
