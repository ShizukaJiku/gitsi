package devstack

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevelopReportsWorkspaceAndStateErrors(t *testing.T) {
	t.Run("workspace cannot be locked", func(t *testing.T) {
		e := fixture(t)
		work := filepath.Join(t.TempDir(), "not-a-directory")
		if err := os.WriteFile(work, []byte("file"), 0o600); err != nil {
			t.Fatal(err)
		}
		e.Work = work
		if _, err := e.Develop(t.Context(), Development{}); err == nil {
			t.Fatal("Develop succeeded without a lockable workspace")
		}
	})
	t.Run("state is malformed", func(t *testing.T) {
		e := fixture(t)
		if err := os.MkdirAll(e.Work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(e.Work, "state.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Develop(t.Context(), Development{}); err == nil || !strings.Contains(err.Error(), "read project state") {
			t.Fatalf("Develop error = %v", err)
		}
	})
}

func TestDevelopStopsOnServiceModelBuildAndPrivateValueErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		model    string
		inputs   []string
		digest   string
		private  string
		wantText string
	}{
		{name: "missing compose snapshot", inputs: nil},
		{name: "service absent from compose", model: `{"services":{"db":{"image":"fixture/db"}}}`},
		{name: "missing declared build input", model: fixtureModel, inputs: []string{"missing.txt"}},
		{name: "build input changed", model: fixtureModel, digest: "stale", wantText: "project build inputs changed"},
		{name: "private values malformed", model: fixtureModel, digest: "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", private: "malformed line\n", wantText: "private values file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			component := Component{Group: "sample", Service: "api", Build: &Build{Inputs: tc.inputs}}
			e := developFailureEngine(t, component, tc.model, tc.digest, tc.private)
			_, err := e.Develop(t.Context(), Development{Action: "follow", Service: "api", Repository: "app"})
			if err == nil {
				t.Fatal("Develop unexpectedly succeeded")
			}
			if tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("Develop error = %v, want containing %q", err, tc.wantText)
			}
		})
	}
}

func developFailureEngine(t *testing.T, component Component, model, digest, private string) Engine {
	t.Helper()
	e := fixture(t)
	e.Work = t.TempDir()
	e.Manifest.Components["api"] = component
	e.Manifest.Repositories = map[string]Repository{}
	e.Manifest.Repositories["app"] = Repository{Branch: "main"}
	e.Bridge = "mirror"
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if args[0] == "git" {
			return []byte(strings.Repeat("a", 40) + "\n"), nil
		}
		return nil, nil
	}
	if private != "" {
		e.Manifest.Environments["local"] = Environment{Private: "private.env"}
		if err := os.WriteFile(filepath.Join(e.Work, "private.env"), []byte(private), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const effective = "effective-current"
	dir := filepath.Join(e.Work, effective)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if model != "" {
		if err := os.WriteFile(filepath.Join(dir, "sample.json"), []byte(model), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if digest == "" {
		digest = "current"
	}
	baseline, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest, Inputs: map[string]string{"api": digest}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, buildSourcesFile), baseline, 0o600); err != nil {
		t.Fatal(err)
	}
	item := Planned{Name: "api", Repo: "app", Kind: "service", Compose: "sample/api", Image: "fixture/api"}
	state := State{
		Applied:   &Plan{Project: e.Manifest.Project, Environment: e.Env, Components: []Planned{item}},
		Source:    e.Source,
		effective: effective,
	}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	return e
}
