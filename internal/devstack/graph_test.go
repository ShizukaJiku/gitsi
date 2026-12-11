package devstack

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// memoryEngine has no Runner: any attempt to read Compose or the filesystem would panic, so these tests prove the graph is
// built from the loaded models alone.
func memoryEngine(env string, components map[string]Component, targets map[string]Target) Engine {
	return Engine{Env: env, Manifest: Manifest{
		Version: 1, Project: "example", Mode: "local",
		Compose:      map[string]Group{"app": {Files: []string{"compose.yaml"}}},
		Environments: map[string]Environment{env: {Targets: targets}},
		Components:   components,
	}}
}

func loadedModels(t *testing.T, app string) map[string]composeModel {
	t.Helper()
	var model composeModel
	if err := json.Unmarshal([]byte(app), &model); err != nil {
		t.Fatal(err)
	}
	return map[string]composeModel{"app": model}
}

func orderInMemory(t *testing.T, e Engine, loaded map[string]composeModel, roots ...string) (Plan, error) {
	t.Helper()
	g, err := e.buildGraph(loaded)
	if err != nil {
		return Plan{}, err
	}
	return e.order(roots, g)
}

func planNames(p Plan) []string {
	var out []string
	for _, item := range p.Components {
		out = append(out, item.Name)
	}
	return out
}

func TestGraphNamesTheStartupCycle(t *testing.T) {
	e := memoryEngine("local", map[string]Component{
		"api":   {Group: "app", Service: "api"},
		"cache": {Group: "app", Service: "cache"},
		"queue": {Group: "app", Service: "queue"},
	}, nil)
	loaded := loadedModels(t, `{"services":{
		"api":{"depends_on":{"cache":{}}},
		"cache":{"links":["queue:q"]},
		"queue":{"network_mode":"service:api"}}}`)
	_, err := orderInMemory(t, e, loaded, "api")
	if err == nil || !strings.Contains(err.Error(), "startup dependency cycle: api -> cache -> queue -> api") {
		t.Fatalf("expected the cycle named in order, got %v", err)
	}
}

func TestGraphRunsPreviousJobsBeforeTheirServices(t *testing.T) {
	e := memoryEngine("local", map[string]Component{
		"api":     {Group: "app", Service: "api"},
		"db":      {Group: "app", Service: "db", Kind: "infra"},
		"migrate": {Group: "app", Service: "migrate"},
	}, nil)
	loaded := loadedModels(t, `{"services":{
		"api":{"image":"example/api","depends_on":{"migrate":{"condition":"service_completed_successfully"}}},
		"db":{"image":"example/db"},
		"migrate":{"image":"example/migrate","depends_on":{"db":{"condition":"service_healthy"}}}}}`)
	p, err := orderInMemory(t, e, loaded, "api")
	if err != nil {
		t.Fatal(err)
	}
	if got := planNames(p); !slices.Equal(got, []string{"db", "migrate", "api"}) {
		t.Fatalf("order = %v", got)
	}
	job, api := p.Components[1], p.Components[2]
	if job.Kind != "job" || job.Action != "run initialization job" || !slices.Equal(job.Requires, []string{"db"}) {
		t.Fatalf("job = %#v", job)
	}
	if api.Kind != "service" || api.Image != "example/api" || !slices.Contains(job.Reasons, "required by api (Compose)") {
		t.Fatalf("api = %#v, job reasons = %v", api, job.Reasons)
	}
	if early := p.early(); !early["db"] || !early["migrate"] || early["api"] {
		t.Fatalf("early = %v", early)
	}
}

func TestGraphServedByPullsLocalBacking(t *testing.T) {
	components := map[string]Component{
		"api":    {Group: "app", Service: "api", Requires: []string{"broker"}},
		"broker": {Kind: "virtual", ServedBy: "svc"},
		"svc":    {Group: "app", Service: "svc"},
	}
	loaded := loadedModels(t, `{"services":{"api":{},"svc":{}}}`)

	// Local: the broker is not a remote target, so selecting its consumer pulls the backing service in.
	p, err := orderInMemory(t, memoryEngine("local", components, nil), loaded, "api")
	if err != nil {
		t.Fatal(err)
	}
	if got := planNames(p); !slices.Equal(got, []string{"svc", "broker", "api"}) {
		t.Fatalf("served_by must pull the backing when local: %v", got)
	}
	if !slices.Contains(p.Components[0].Reasons, "serves broker") {
		t.Fatalf("backing reason = %v", p.Components[0].Reasons)
	}

	// Remote: the broker resolves to the edge, so its local backing must not be started.
	targets := map[string]Target{"broker": {AddressVar: "DEV_BROKER", Port: 1414, Protocol: "TCP"}}
	p, err = orderInMemory(t, memoryEngine("dev", components, targets), loaded, "api")
	if err != nil {
		t.Fatal(err)
	}
	if got := planNames(p); slices.Contains(got, "svc") {
		t.Fatalf("a remote destination must not pull its local backing: %v", got)
	}
}

func TestGraphResolvesRemoteDestinations(t *testing.T) {
	targets := map[string]Target{"db": {AddressVar: "DEV_DB", Port: 5432, Protocol: "TCP", Consumers: []string{"api"}}}
	e := memoryEngine("dev", map[string]Component{
		"api":  {Group: "app", Service: "api", Requires: []string{"db"}},
		"db":   {Group: "app", Service: "db", Requires: []string{"seed"}},
		"seed": {Group: "app", Service: "seed"},
	}, targets)
	p, err := orderInMemory(t, e, loadedModels(t, `{"services":{"api":{},"db":{},"seed":{}}}`), "api")
	if err != nil {
		t.Fatal(err)
	}
	if got := planNames(p); !slices.Equal(got, []string{"db", "api"}) {
		t.Fatalf("a remote destination must not pull its local dependencies: %v", got)
	}
	db := p.Components[0]
	if db.Kind != "remote" || db.Action != "validate destination" || db.Target != "edge:DEV_DB" || db.Port != 5432 ||
		db.Protocol != "TCP" || len(db.Requires) != 0 || db.Compose != "" {
		t.Fatalf("remote = %#v", db)
	}

	// Consumers are optional: undeclared, they are the selected components that require the destination.
	targets["db"] = Target{AddressVar: "DEV_DB", Port: 5432, Protocol: "TCP"}
	p, err = orderInMemory(t, memoryEngine("dev", e.Manifest.Components, targets), loadedModels(t, `{"services":{"api":{},"db":{},"seed":{}}}`), "api")
	if err != nil || !slices.Equal(p.Components[0].Consumers, []string{"api"}) {
		t.Fatalf("derived consumers = %v, %v", p.Components[0].Consumers, err)
	}

	// A remote destination selected with no service that consumes it: no consumers, so doctor can warn its listener is never made.
	noConsumer := map[string]Target{"db": {AddressVar: "DEV_DB", Port: 5432, Protocol: "TCP"}}
	p, err = orderInMemory(t, memoryEngine("dev", e.Manifest.Components, noConsumer), loadedModels(t, `{"services":{"api":{},"db":{},"seed":{}}}`), "db")
	if err != nil || len(p.Components[0].Consumers) != 0 {
		t.Fatalf("a destination with no consuming service must have no consumers: %+v, %v", p.Components[0].Consumers, err)
	}

	// Compose would start the remote service next to the local one: the plan must refuse it rather than resolve it twice.
	_, err = orderInMemory(t, e, loadedModels(t, `{"services":{"api":{"depends_on":{"db":{}}},"db":{},"seed":{}}}`), "api")
	if err == nil || !strings.Contains(err.Error(), "api: Compose requires local service db, but dev resolves it remotely") {
		t.Fatalf("expected a local service depending on a remote one to fail, got %v", err)
	}
}
