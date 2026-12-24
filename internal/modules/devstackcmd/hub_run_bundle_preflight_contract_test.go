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

func TestHubRunRejectsAmbiguousAndInvalidPlanSources(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}
	for _, tc := range []struct {
		name string
		req  request
		want string
	}{
		{name: "revision and bundle", req: request{Project: "shop", Environment: "dev", Revision: "registered", Item: "0123456789abcdef"}, want: "choose a registered project revision or an uploaded bundle"},
		{name: "invalid bundle ID", req: request{Project: "shop", Environment: "dev", Item: "../bundle"}, want: "invalid project bundle ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			_, err = hubRun(t.Context(), env, "plan", raw, func(hubop.Event) {})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("hubRun plan source validation = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestHubRunRegisteredReportsMissingProject(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	cfg := config.Default()
	cfg.Role = config.RoleHub
	raw, err := json.Marshal(request{Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = hubRun(t.Context(), &module.Env{Config: cfg}, "registered", raw, func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "no project shop is registered on the hub (registered: none)") {
		t.Fatalf("hubRun registered for an absent project = %v", err)
	}
}

func TestHubRunRejectsAnUnknownVerbAfterLoadingRegisteredSource(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	manifest := devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub", Compose: checkoutCompose(), Environments: map[string]devstack.Environment{"dev": {}},
		Components: map[string]devstack.Component{"api": {Kind: "service", Group: "g", Service: "api"}},
	}
	path := writeCheckoutManifest(t, manifest)
	registration, err := devstack.RegisterProject(work, path, manifest)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Revision: registration.Digest})
	if err != nil {
		t.Fatal(err)
	}
	_, err = hubRun(t.Context(), &module.Env{Config: cfg}, "unknown", raw, func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "unknown hub devstack operation") {
		t.Fatalf("hubRun unknown verb = %v", err)
	}
}
