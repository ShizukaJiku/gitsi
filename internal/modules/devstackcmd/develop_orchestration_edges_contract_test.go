package devstackcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopHubFollowChecksProxyAndAppliedSources(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(map[string]any{
		"effective": "snapshot",
		"applied":   devstack.Plan{Environment: "dev", Components: []devstack.Planned{{Name: "api", Kind: "service", Repo: "orders"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), state, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	cfg := config.Default()
	cfg.Role = config.RoleHub
	var stderr bytes.Buffer
	env := &module.Env{Config: cfg, Stderr: &stderr}
	args := []string{"-project", "shop", "-service", "api"}

	t.Run("proxy validation", func(t *testing.T) {
		t.Setenv("GITSI_GATEWAY_CONTROL", "0.0.0.0:9182")
		err := develop(t.Context(), env, "follow", args)
		if err == nil || !strings.Contains(err.Error(), "GITSI_GATEWAY_CONTROL must be a loopback") {
			t.Fatalf("follow with non-loopback hub control = %v", err)
		}
	})

	t.Run("missing applied source baseline", func(t *testing.T) {
		t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:9182")
		followArgs := append(append([]string(nil), args...), "-no-proxy")
		err := develop(t.Context(), env, "follow", followArgs)
		if err == nil || !strings.Contains(err.Error(), "run up once with the current Gitsi") {
			t.Fatalf("follow without applied source baseline = %v", err)
		}
	})
}

func TestLoadedProjectsReportsWorkspaceAndRegistrationReadErrors(t *testing.T) {
	t.Run("invalid registration", func(t *testing.T) {
		root := t.TempDir()
		work := filepath.Join(root, "shop")
		registry := filepath.Join(work, "registry")
		if err := os.MkdirAll(registry, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(registry, "registered"), []byte("invalid-digest\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GITSI_DEVSTACK_HOME", root)
		if _, err := loadedProjects(&module.Env{}); err == nil || !strings.Contains(err.Error(), "invalid registered project revision") {
			t.Fatalf("invalid registration error = %v", err)
		}
	})
}

func TestListProjectsRejectsExtraArguments(t *testing.T) {
	err := listProjects(t.Context(), &module.Env{Stderr: &bytes.Buffer{}}, []string{"shop"})
	if err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack projects") {
		t.Fatalf("list projects with an argument = %v", err)
	}
}

func TestWriteIdeaAttachReportsReadFailure(t *testing.T) {
	work := t.TempDir()
	target := filepath.Join(work, ".idea", "runConfigurations", "Gitsi_shop_api.xml")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeIdeaAttach(work, "shop", "api", 5005); err == nil {
		t.Fatal("directory at the configuration path was accepted")
	}
}
