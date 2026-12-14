package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWatchReportsUnreadableBaselineAndSuppressesRepeatedBuildInputFailure(t *testing.T) {
	e := fixture(t)
	e.Work = t.TempDir()
	e.Bridge = t.TempDir()
	e.Manifest.Mode = "hub"
	e.Manifest.Repositories = map[string]Repository{"shop": {Branch: "main"}}
	component := e.Manifest.Components["api"]
	component.Repo, component.Build = "shop", &Build{Inputs: []string{"build-input.txt"}}
	e.Manifest.Components["api"] = component
	path := filepath.Join(e.Source, "build-input.txt")
	if err := os.WriteFile(path, []byte("new build recipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := State{Source: e.Source, Applied: &Plan{
		Project: "example", Environment: e.Env,
		Components: []Planned{{Name: "api", Kind: "service", Repo: "shop"}},
		Revisions:  map[string]string{"shop": strings.Repeat("a", 40)},
	}}
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if _, err := e.refreshMirrors(t.Context(), "", &output); err == nil || !strings.Contains(err.Error(), "run up once") {
		t.Fatalf("missing snapshot returned %v", err)
	}
	state.effective = "effective-current"
	if err := e.save(&state); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(e.Work, state.effective)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	baseline := filepath.Join(dir, buildSourcesFile)
	if err := os.WriteFile(baseline, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.refreshMirrors(t.Context(), "", &output); err == nil || !strings.Contains(err.Error(), "read applied build sources") {
		t.Fatalf("malformed baseline returned %v", err)
	}
	data, err := json.Marshal(appliedBuildSources{Manifest: e.Manifest, Inputs: map[string]string{"api": "old hash"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baseline, data, 0o600); err != nil {
		t.Fatal(err)
	}
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		if !strings.Contains(strings.Join(args, " "), "refs/gitsi/mirror/main^{commit}") {
			t.Fatalf("unexpected command before build input validation: %v", args)
		}
		return []byte(strings.Repeat("b", 40)), nil
	}
	attempt, err := e.refreshMirrors(t.Context(), "", &output)
	if attempt == "" || err == nil || !strings.Contains(err.Error(), "build inputs changed") {
		t.Fatalf("changed recipe returned attempt %q, error %v", attempt, err)
	}
	if next, err := e.refreshMirrors(t.Context(), attempt, &output); next != attempt || err != nil {
		t.Fatalf("repeat returned attempt %q, error %v", next, err)
	}
	if output.Len() != 0 {
		t.Fatalf("watch reported a deployment that did not happen: %q", output.String())
	}
}
