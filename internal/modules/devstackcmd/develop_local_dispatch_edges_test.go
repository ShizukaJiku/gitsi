package devstackcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestLoadedProjectsReturnsWorkspaceAndReadDirectoryErrors(t *testing.T) {
	t.Run("hub layout lookup", func(t *testing.T) {
		t.Setenv("GITSI_DEVSTACK_HOME", "")
		cfg := config.Default()
		cfg.Role = config.RoleEdge
		want := errors.New("hub layout is unavailable")
		env := &module.Env{Config: cfg, LayoutFn: func(context.Context) (layout.Layout, error) {
			return layout.Layout{}, want
		}}
		if _, err := loadedProjects(env); !errors.Is(err, want) {
			t.Fatalf("loadedProjects layout error = %v", err)
		}
	})

}

func TestListProjectsReturnsFlagParseErrors(t *testing.T) {
	if err := listProjects(t.Context(), &module.Env{Stderr: &strings.Builder{}}, []string{"-unknown"}); err == nil {
		t.Fatal("unknown list-projects flag succeeded")
	}
}

func TestDevelopmentCommandHandlersValidateTheirActionArguments(t *testing.T) {
	env := &module.Env{Config: config.Default(), Stderr: &strings.Builder{}}
	for _, command := range developmentCommands()[1:] {
		t.Run(command.Name, func(t *testing.T) {
			err := command.Run(t.Context(), env, []string{"unexpected"})
			if err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack "+command.Name) {
				t.Fatalf("%s command validation = %v", command.Name, err)
			}
		})
	}
}

func TestDevelopReturnsEdgeAndHubSelectionErrors(t *testing.T) {
	t.Run("edge dispatch", func(t *testing.T) {
		cfg := config.Default()
		cfg.Role = config.RoleEdge
		err := develop(t.Context(), &module.Env{Config: cfg}, "undo", []string{"-project", "shop", "-service", "api"})
		if err == nil || strings.Contains(err.Error(), "runs on the hub") {
			t.Fatalf("edge undo did not dispatch to the hub path: %v", err)
		}
	})

	t.Run("no matching applied service", func(t *testing.T) {
		t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
		cfg := config.Default()
		cfg.Role = config.RoleHub
		err := develop(t.Context(), &module.Env{Config: cfg}, "follow", []string{"-project", "shop", "-service", "api", "-no-proxy"})
		if err == nil || !strings.Contains(err.Error(), "no applied service matched") {
			t.Fatalf("unmatched hub service = %v", err)
		}
	})

	t.Run("debug from outside a repository", func(t *testing.T) {
		t.Chdir(t.TempDir())
		cfg := config.Default()
		cfg.Role = config.RoleHub
		err := develop(t.Context(), &module.Env{Config: cfg}, "debug", []string{"-project", "shop", "-service", "api", "-no-proxy"})
		if err == nil || !strings.Contains(err.Error(), "run from the service repository") {
			t.Fatalf("debug outside a repository = %v", err)
		}
	})

	t.Run("invalid project state", func(t *testing.T) {
		root := t.TempDir()
		work := filepath.Join(root, "shop")
		if err := os.MkdirAll(work, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, "state.json"), []byte("not-json"), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GITSI_DEVSTACK_HOME", root)
		cfg := config.Default()
		cfg.Role = config.RoleHub
		err := develop(t.Context(), &module.Env{Config: cfg}, "follow", []string{"-project", "shop", "-service", "api", "-no-proxy"})
		if err == nil || !strings.Contains(err.Error(), "read project state") {
			t.Fatalf("invalid project state = %v", err)
		}
	})
}

func TestDevelopTestActionRoutesThroughRunTests(t *testing.T) {
	_, work := writeAppliedDevProject(t)
	snapshot := filepath.Join(work, "snapshot")
	if err := os.MkdirAll(snapshot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, ".build-sources.json"), []byte(`{"Manifest":{"components":{"api":{}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	gitInDir(t, repo, "init", "-q")
	gitInDir(t, repo, "config", "--local", "gitsi.devstackRepo", "orders")
	t.Chdir(repo)

	cfg := config.Default()
	cfg.Role = config.RoleHub
	err := develop(t.Context(), &module.Env{Config: cfg}, "test", []string{"-project", "shop", "-service", "api", "-test", "FastTest"})
	if err == nil || !strings.Contains(err.Error(), "has no Maven build") {
		t.Fatalf("develop test action = %v", err)
	}
}
