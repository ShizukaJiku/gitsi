package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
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
