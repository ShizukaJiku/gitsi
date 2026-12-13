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

func TestCheckoutStopsBeforeHubLayoutOnInvalidProjects(t *testing.T) {
	t.Run("non-hub manifest", func(t *testing.T) {
		env := checkoutEnv(t)
		path := writeCheckoutManifest(t, devstack.Manifest{
			Version: 1, Project: "shop", Mode: "local", Compose: checkoutCompose(), Environments: map[string]devstack.Environment{"local": {}},
			Components: map[string]devstack.Component{"api": {Kind: "service", Group: "g", Service: "api"}},
		})
		err := checkout(context.Background(), env, []string{"--manifest", path, "--service", "api"})
		if err == nil || !strings.Contains(err.Error(), "requires a hub project manifest") {
			t.Fatalf("checkout with a local manifest = %v", err)
		}
	})

	t.Run("component has no repository", func(t *testing.T) {
		env := checkoutEnv(t)
		path := writeCheckoutManifest(t, devstack.Manifest{
			Version: 1, Project: "shop", Mode: "hub", Compose: checkoutCompose(), Environments: map[string]devstack.Environment{"dev": {}},
			Components: map[string]devstack.Component{"api": {Kind: "service", Group: "g", Service: "api"}},
		})
		err := checkout(context.Background(), env, []string{"--manifest", path, "--service", "api"})
		if err == nil || !strings.Contains(err.Error(), `component "api" has no repository`) {
			t.Fatalf("checkout with a component lacking a repo = %v", err)
		}
	})

	t.Run("registered component is absent", func(t *testing.T) {
		env := checkoutEnv(t)
		work := filepath.Join(os.Getenv("GITSI_DEVSTACK_HOME"), "shop")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		manifest := devstack.Manifest{Version: 1, Project: "shop", Mode: "hub", Compose: checkoutCompose(), Environments: map[string]devstack.Environment{"dev": {}},
			Repositories: map[string]devstack.Repository{"api": {Origin: "https://example.invalid/api.git", Branch: "main"}},
			Components:   map[string]devstack.Component{"api": {Kind: "service", Group: "g", Service: "api", Repo: "api", Image: "api:local", Build: &devstack.Build{Command: []string{"echo"}}}},
		}
		path := writeCheckoutManifest(t, manifest)
		if _, err := devstack.RegisterProject(work, path, manifest); err != nil {
			t.Fatal(err)
		}
		err := checkout(context.Background(), env, []string{"--project", "shop", "--service", "missing"})
		if err == nil || !strings.Contains(err.Error(), `component "missing" has no repository`) {
			t.Fatalf("checkout with an absent component = %v", err)
		}
	})
}

func checkoutEnv(t *testing.T) *module.Env {
	t.Helper()
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	return &module.Env{Config: cfg}
}

func writeCheckoutManifest(t *testing.T, manifest devstack.Manifest) string {
	t.Helper()
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(path, document, 0o600); err != nil {
		t.Fatal(err)
	}
	if manifest.Compose != nil {
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "compose.yml"), []byte("services:\n  api:\n    image: test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func checkoutCompose() map[string]devstack.Group {
	return map[string]devstack.Group{"g": {Files: []string{"compose.yml"}}}
}
