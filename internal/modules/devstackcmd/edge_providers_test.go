package devstackcmd

import (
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
