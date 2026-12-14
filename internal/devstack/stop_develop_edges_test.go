package devstack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStopReturnsLockAndStateReadFailures(t *testing.T) {
	t.Run("cannot create workspace lock", func(t *testing.T) {
		work := filepath.Join(t.TempDir(), "workspace")
		if err := os.WriteFile(work, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (Engine{Work: work}).Stop(context.Background(), nil); err == nil {
			t.Fatal("Stop accepted a workspace path that is a file")
		}
	})
	t.Run("invalid saved state", func(t *testing.T) {
		work := t.TempDir()
		if err := os.WriteFile(filepath.Join(work, "state.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (Engine{Work: work}).Stop(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "read project state") {
			t.Fatalf("Stop with malformed state = %v", err)
		}
	})
}

func TestDevelopRejectsUnsupportedAndUnavailableOperations(t *testing.T) {
	for _, tc := range []struct {
		name, action, want string
		build              bool
	}{
		{name: "service has no build", action: "undo", want: "selected service has no repository build"},
		{name: "debug not enabled", action: "debug", want: "does not declare JVM debugging", build: true},
		{name: "follow without mirror", action: "follow", want: "requires the hub's mirror directory", build: true},
		{name: "undo without previous version", action: "undo", want: "has no previous deployment", build: true},
		{name: "unknown action", action: "restart", want: "unknown development action", build: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := engineWithAppliedService(t, tc.build)
			_, err := e.Develop(t.Context(), Development{Action: tc.action, Service: "api", Repository: "app"})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Develop error = %v, want %q", err, tc.want)
			}
		})
	}
}

func engineWithAppliedService(t *testing.T, withBuild bool) Engine {
	t.Helper()
	e := fixture(t)
	e.Work = filepath.Join(t.TempDir(), "work")
	e.Manifest.Repositories = map[string]Repository{"app": {Branch: "main"}}
	component := e.Manifest.Components["api"]
	component.Repo = "app"
	component.Group = "sample"
	component.Service = "api"
	if withBuild {
		component.Build = &Build{Command: []string{"fixture-build"}}
	}
	e.Manifest.Components["api"] = component
	effective := filepath.Join(e.Work, "effective")
	if err := os.MkdirAll(effective, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(effective, "sample.json"), []byte(`{"services":{"api":{"image":"fixture/api"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	baseline, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(effective, buildSourcesFile), baseline, 0o600); err != nil {
		t.Fatal(err)
	}
	item := Planned{Name: "api", Repo: "app", Kind: "service", Compose: "sample/api", Image: "fixture/api"}
	state := State{Applied: &Plan{Project: e.Manifest.Project, Environment: e.Env, Components: []Planned{item}}, Source: e.Source, effective: "effective"}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	return e
}
