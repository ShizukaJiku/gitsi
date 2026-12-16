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

func TestProjectsListsRegisteredAndAppliedWorkspaces(t *testing.T) {
	root := filepath.Join(t.TempDir(), "workspaces")
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	var out bytes.Buffer
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &out}
	if err := listProjects(t.Context(), env, nil); err != nil || !strings.Contains(out.String(), "No registered or applied") {
		t.Fatalf("empty projects: %q, %v", out.String(), err)
	}
	manifest := devstack.Manifest{Version: 1, Project: "registered", Mode: "hub",
		Environments: map[string]devstack.Environment{"dev": {}}}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(source, document, 0o600); err != nil {
		t.Fatal(err)
	}
	registration, err := devstack.RegisterProject(filepath.Join(root, manifest.Project), source, manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"applied", "empty", "INVALID"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state := filepath.Join(root, "applied", "state.json")
	if err := os.WriteFile(state, []byte(`{"applied":{"environment":"dev","requested":["api","worker"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := listProjects(t.Context(), env, nil); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "applied (dev)  api, worker\nregistered (registered)\n" {
		t.Fatalf("project list %q", got)
	}
	// a project given as an operand is explained, in every command that takes --project
	for _, tc := range []struct {
		verb string
		args []string
		want string
	}{
		{"status", []string{"applied"}, "gitsi devstack status --project applied --env dev"},
		{"plan", []string{"registered", "(registered)"}, "gitsi devstack plan --project registered --env <env>"},
		{"status", []string{"api"}, "use --service"},
	} {
		if err := (mod{}).run(t.Context(), env, tc.verb, true, true, tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %v: %v", tc.verb, tc.args, err)
		}
	}
	if err := develop(t.Context(), env, "follow", []string{"applied (dev)"}); err == nil || !strings.HasSuffix(err.Error(), "gitsi devstack follow --project applied") {
		t.Errorf("follow: %v", err)
	}
	env.JSON = true
	out.Reset()
	if err := listProjects(t.Context(), env, nil); err != nil {
		t.Fatal(err)
	}
	var projects []appliedProject
	if err := json.Unmarshal(out.Bytes(), &projects); err != nil || len(projects) != 2 ||
		projects[0].Environment != "dev" || projects[1].Registered != registration.Digest {
		t.Fatalf("JSON projects %q: %v", out.String(), err)
	}
	if err := os.WriteFile(state, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := listProjects(t.Context(), env, nil); err == nil || !strings.Contains(err.Error(), "read project state") {
		t.Fatalf("corrupt workspace returned %v", err)
	}
}
