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

func TestHubRunDoctorDiagnosesThePinnedProjectAndReportsStaleSource(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub",
		Environments: map[string]devstack.Environment{"dev": {}},
		Components:   map[string]devstack.Component{"api": {Kind: "virtual"}},
		Selections:   map[string][]string{"default": {"api"}},
	}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(source, document, 0o600); err != nil {
		t.Fatal(err)
	}
	registered, err := devstack.RegisterProject(work, source, manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, []byte("changed after registration"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Revision: registered.Digest, Roots: []string{"api"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := hubRun(t.Context(), &module.Env{Config: cfg}, "doctor", raw, func(hubop.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := got.(struct {
		Findings []devstack.Finding `json:"findings"`
	})
	if !ok {
		t.Fatalf("doctor reply type %T", got)
	}
	foundStale := false
	for _, finding := range reply.Findings {
		if finding.Side == "hub" && finding.Subject == "registration" && strings.Contains(finding.Message, "changed afterwards") {
			foundStale = true
		}
	}
	if !foundStale {
		t.Fatalf("doctor omitted stale registered source finding: %+v", reply.Findings)
	}
}
