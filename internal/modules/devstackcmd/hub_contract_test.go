package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func TestRegisteredHubPlansPinnedRevisionAndStoresPrivateValues(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	work := filepath.Join(root, "shop")
	source := filepath.Join(t.TempDir(), "devstack.yml")
	const content = `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{"private":"values.json"}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := devstack.Read(t.Context(), nil, source)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := devstack.RegisterProject(work, source, m)
	if err != nil {
		t.Fatal(err)
	}
	env, _, _ := edgeEnv(&hubFake{})
	req := request{Verb: "plan", Project: "shop", Environment: "dev", Revision: reg.Digest, Roots: []string{"api"}}
	var plan devstack.Plan
	if err := remote(t.Context(), env, req, &plan); err != nil || len(plan.Errors) != 0 ||
		len(plan.Components) != 1 || plan.Components[0].Name != "api" {
		t.Fatalf("registered plan %+v, error %v", plan, err)
	}
	req.Item = "0011223344556677"
	if err := remote(t.Context(), env, req, &plan); err == nil || !strings.Contains(err.Error(), "or an uploaded bundle") {
		t.Fatalf("ambiguous source returned %v", err)
	}
	req = request{Verb: "setvalues", Project: "shop", Environment: "dev"}
	var reply struct{ Stored int }
	if err := remote(t.Context(), env, req, &reply); err == nil || !strings.Contains(err.Error(), "between 1 and 200") {
		t.Fatalf("empty import returned %v", err)
	}
	req.Values = map[string]string{"APP_TOKEN": "fixture-secret"}
	if err := remote(t.Context(), env, req, &reply); err != nil || reply.Stored != 1 {
		t.Fatalf("import replied %+v, error %v", reply, err)
	}
	data, err := os.ReadFile(filepath.Join(work, "values.json"))
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]string
	if err := json.Unmarshal(data, &values); err != nil || values["APP_TOKEN"] != "fixture-secret" {
		t.Fatal("the hub did not persist the requested value")
	}
	req.Verb, req.Values = "config", nil
	var configReply struct{ Keys map[string]bool }
	if err := remote(t.Context(), env, req, &configReply); err != nil || len(configReply.Keys) != 0 {
		t.Fatalf("keys for a selection without runtime variables: %+v, %v", configReply, err)
	}
}
