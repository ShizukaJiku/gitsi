package devstack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestForPlanUpdatesEnvironmentAndLoadsAlternateHubSource(t *testing.T) {
	e := Engine{Env: "local", Source: "original", Manifest: Manifest{Mode: "hub"}, Run: Exec}
	unchanged, err := e.forPlan(context.Background(), nil, "alternate")
	if err != nil || unchanged.Source != "original" || unchanged.Env != "local" {
		t.Fatalf("nil plan changed engine: %+v, %v", unchanged, err)
	}
	p := &Plan{Environment: "dev"}
	local, err := e.forPlan(context.Background(), p, "original")
	if err != nil || local.Env != "dev" || local.Source != "original" {
		t.Fatalf("same-source plan = %+v, %v", local, err)
	}
	alternate := t.TempDir()
	want := Manifest{Version: 1, Project: "shop", Mode: "hub", Compose: map[string]Group{"app": {Files: []string{"compose.yml"}}},
		Components: map[string]Component{"api": {Group: "app", Service: "api"}}, Environments: map[string]Environment{"dev": {}}}
	raw, err := json.Marshal(map[string]Manifest{"x-devstack": want})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(alternate, "devstack.yml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := e.forPlan(context.Background(), p, alternate)
	if err != nil || loaded.Source != alternate || loaded.Env != "dev" || loaded.Manifest.Project != "shop" {
		t.Fatalf("alternate hub source = %+v, %v", loaded, err)
	}
	if _, err := e.forPlan(context.Background(), p, filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing alternate manifest accepted")
	}
}
