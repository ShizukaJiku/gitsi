package devstackcmd

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// Every destination the edge answers itself gets its handler, not only the last one.
func TestEveryProviderTargetIsServed(t *testing.T) {
	env := &module.Env{Config: config.Default()}
	env.Config.Providers = map[string][]string{"mine": {"git", "--version"}}
	targets := map[string]devstack.Target{
		"tokens":  {Provider: "azd-token", AddressVar: "TOKEN"},
		"secrets": {Provider: "mine", AddressVar: "SECRET"},
		"db":      {AddressVar: "DB"},
	}
	e := devstack.Engine{Env: "dev", Manifest: devstack.Manifest{Environments: map[string]devstack.Environment{"dev": {Targets: targets}}},
		EdgeValues: map[string]string{"TOKEN": "127.0.0.1:4001", "SECRET": "127.0.0.1:4002", "DB": "192.0.2.5:5432"}}
	plan := devstack.Plan{}
	for _, name := range []string{"tokens", "secrets", "db"} {
		plan.Components = append(plan.Components, devstack.Planned{Name: name, Kind: "remote"})
	}
	served, err := edgeProviders(env, e, plan)
	if err != nil || len(served) != 2 || served["127.0.0.1:4001"] == nil || served["127.0.0.1:4002"] == nil {
		t.Fatalf("%v %v", served, err)
	}
	// one address cannot answer for two providers
	e.EdgeValues["SECRET"] = "127.0.0.1:4001"
	if _, err := edgeProviders(env, e, plan); err == nil || !strings.Contains(err.Error(), "127.0.0.1:4001") {
		t.Fatalf("%v", err)
	}
}

// Each request a provider answers leaves a record with what was asked, never what was answered.
func TestProviderRequestsAreAudited(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	env := &module.Env{Config: config.Default()}
	env.Config.Providers = map[string][]string{"mine": {"git", "--version"}}
	handler, err := providerHandler(env, "mine")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("GET", "/?resource=https://vault.example", nil))
	log, err := os.ReadFile(filepath.Join(dir, ".gitsi", "audit.log"))
	if err != nil || !strings.Contains(string(log), "devstack.provider\tmine resource=https://vault.example status=200") {
		t.Fatalf("%q %v", log, err)
	}
	if strings.Contains(string(log), "git version") || !strings.Contains(w.Body.String(), "git version") {
		t.Fatalf("the answer goes to the caller, not to the log: %q %q", w.Body.String(), log)
	}
}
