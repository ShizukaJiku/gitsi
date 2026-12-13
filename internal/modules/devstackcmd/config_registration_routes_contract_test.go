package devstackcmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigGeneratedHumanOutputWhenNoOverridesExist(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", filepath.Join(root, "work"))
	manifest := filepath.Join(root, "devstack.yml")
	document := `{"x-devstack":{"version":1,"project":"shop","mode":"local","environments":{"local":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(manifest, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	var output strings.Builder
	env := &module.Env{Config: config.Default(), Stdout: &output, Stderr: &output}
	if err := configValues(t.Context(), env, []string{"generated", "--manifest", manifest}); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); got != "No Compose override is generated for this environment.\n" {
		t.Fatalf("generated output = %q", got)
	}
}

func TestRegisterProjectReportsHumanCreatedAndUnchangedResults(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", filepath.Join(root, "registered"))
	source := filepath.Join(root, "devstack.yml")
	document := `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	var output strings.Builder
	env := &module.Env{Config: cfg, Stdout: &output, Stderr: &output}
	for _, want := range []string{"Registered shop (", "Unchanged: shop is already registered ("} {
		output.Reset()
		if err := registerProject(t.Context(), env, []string{"--manifest", source}); err != nil {
			t.Fatal(err)
		}
		got := output.String()
		if !strings.HasPrefix(got, want) || !strings.HasSuffix(got, ").\n") {
			t.Fatalf("register output = %q, want prefix %q", got, want)
		}
	}
}

func TestLiveRoutesPropagatesInvalidAppliedPrivateValues(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "private.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(devstack.State{Applied: &devstack.Plan{Project: "shop", Environment: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Environments: map[string]devstack.Environment{
		"dev": {Private: "private.json"},
	}}}
	if _, err := liveRoutes(context.Background(), e); err == nil || !strings.Contains(err.Error(), "private values file") {
		t.Fatalf("routes with invalid applied private values = %v", err)
	}
}
