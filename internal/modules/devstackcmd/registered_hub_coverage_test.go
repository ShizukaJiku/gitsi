package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestHubRegisteredProjectReturnsItsRevisionAndSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := devstack.Manifest{Version: 1, Project: "shop", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {}}}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(work, "devstack.yml")
	if err := os.WriteFile(filename, document, 0o600); err != nil {
		t.Fatal(err)
	}
	registered, err := devstack.RegisterProject(work, filename, manifest)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, err := json.Marshal(request{Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := hubRun(t.Context(), env, "registered", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	info, ok := got.(devstack.Registration)
	if !ok || info.Digest != registered.Digest || info.Source != "current" {
		t.Fatalf("registered project = %#v (%T)", got, got)
	}
}

func TestHubStatusCanObserveAnAppliedRemoteDestination(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"source":  filepath.Join(work, "missing-source"),
		"applied": devstack.Plan{Project: "shop", Environment: "dev", Components: []devstack.Planned{{Name: "database", Kind: "remote"}}},
	}
	rawState, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), rawState, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Observe: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := hubRun(t.Context(), env, "status", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	status, ok := got.(devstack.State)
	if !ok || status.Destinations["database"] != "hub gateway unavailable" {
		t.Fatalf("observed hub status = %#v (%T)", got, got)
	}
	if strings.Contains(status.Destinations["database"], "secret") {
		t.Fatalf("unexpected observation: %v", status.Destinations)
	}
}
