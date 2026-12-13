package devstack

import (
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"
)

func TestOrderAddsGatewayForSelectedRemoteRoutes(t *testing.T) {
	e := memoryEngine("dev", map[string]Component{
		"api": {Group: "app", Service: "api"},
		"db":  {Group: "app", Service: "db"},
	}, map[string]Target{"db": {AddressVar: "DEV_DB", Port: 5432}})
	e.Manifest.Routing = &Routing{Proxy: "api", Routes: map[string]Route{
		"db":       {Listen: 15432, TLSNameVar: "DB_TLS"},
		"db-alias": {Remote: "db", Listen: 25432},
	}}
	p, err := orderInMemory(t, e, loadedModels(t, `{"services":{"api":{},"db":{}}}`), "db")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(planNames(p), []string{"db", "api"}) {
		t.Fatalf("route plan order = %v", planNames(p))
	}
	db := p.Components[0]
	if db.Gateway != "api:15432" || !slices.Equal(db.Values, []string{"required:DB_TLS"}) {
		t.Fatalf("routed destination = %#v", db)
	}
}

func TestResolveVersionsReadsLocalRepositoryClone(t *testing.T) {
	e := fixture(t)
	e.Manifest.Repositories = map[string]Repository{"api": {Path: "checkouts/api", Branch: "main"}}
	const commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	e.Run = func(_ context.Context, _ string, _ map[string]string, _ io.Reader, args ...string) ([]byte, error) {
		want := gitCommand("-C", filepath.Join(e.Source, "checkouts/api"), "rev-parse", "--verify", "refs/heads/main^{commit}")
		if !slices.Equal(args, want) {
			t.Fatalf("local repository command = %v, want %v", args, want)
		}
		return []byte(commit + "\n"), nil
	}
	p := Plan{Revisions: map[string]string{"api": ""}}
	if err := e.ResolveVersions(t.Context(), &p); err != nil {
		t.Fatal(err)
	}
	if p.Revisions["api"] != commit {
		t.Fatalf("resolved local revision = %q", p.Revisions["api"])
	}
}
