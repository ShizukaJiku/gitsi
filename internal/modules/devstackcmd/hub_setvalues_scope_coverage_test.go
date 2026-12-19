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
	"strconv"
)

func TestHubSetValuesRejectsEmptyAndEdgeOwnedValues(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub",
		Components: map[string]devstack.Component{"app": {Kind: "virtual"}},
		Selections: map[string][]string{"default": {"app"}},
		Environments: map[string]devstack.Environment{"dev": {
			Targets: map[string]devstack.Target{"app": {AddressVar: "DB_ADDR", Port: 5432, Network: "app", Protocol: "TCP"}},
		}},
	}
	document, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(work, "devstack.yml")
	if err := os.WriteFile(filename, document, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := devstack.RegisterProject(work, filename, manifest); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleHub
	env := &module.Env{Config: cfg}

	for _, tc := range []struct {
		name, want string
		values     map[string]string
	}{
		{name: "empty", want: "send between 1 and 200 values"},
		{name: "201 values", want: "send between 1 and 200 values", values: numbered(201)},
		{name: "edge-owned", want: "belong(s) to the edge", values: map[string]string{"DB_ADDR": "db:5432"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Values: tc.values})
			if err != nil {
				t.Fatal(err)
			}
			_, err = hubRun(t.Context(), env, "setvalues", raw, func(hubop.Event) {})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("hubRun setvalues error = %v, want %q", err, tc.want)
			}
		})
	}
	raw, err := json.Marshal(request{Project: "shop", Environment: "dev", Values: numbered(200)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hubRun(t.Context(), env, "setvalues", raw, func(hubop.Event) {}); err != nil && strings.Contains(err.Error(), "between 1 and 200") {
		t.Fatalf("200 values: %v", err)
	}
}

func numbered(n int) map[string]string {
	m := map[string]string{}
	for i := range n {
		m["VALUE_"+strconv.Itoa(i)] = "x"
	}
	return m
}
