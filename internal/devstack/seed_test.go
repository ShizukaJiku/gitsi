package devstack

import (
	"strings"
	"testing"
)

func TestSeedScriptsFillsTheConnectionAndLoadHint(t *testing.T) {
	e := Engine{EdgeValues: map[string]string{
		"DEV_ADDR": "server.postgres.database.azure.com:5432",
		"DEV_DB":   "newobw",
		"DEV_USER": "me@corp.com",
	}}
	t.Setenv("PATH", "") // EdgeValue falls back to os.Getenv; keep it from reading the real environment
	target := Target{AddressVar: "DEV_ADDR", Seed: &TargetSeed{
		Kind: "postgres", DatabaseVar: "DEV_DB", UserVar: "DEV_USER",
		Schemas: []string{"sc_floorplan", "sc_storage"}, LoadHint: "put it in datos/postgres/{database}/ then .\\ds.ps1 init",
	}}
	extract, load, err := e.SeedScripts("db-canal", target)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"azd auth token --scope https://ossrdbms-aad.database.windows.net/.default",
		"postgres:18-alpine",
		"host=server.postgres.database.azure.com port=5432 dbname=newobw user=me@corp.com sslmode=require",
		"-n sc_floorplan -n sc_storage",
		"-f /out/newobw-schema.sql",
	} {
		if !strings.Contains(extract, want) {
			t.Fatalf("extract missing %q:\n%s", want, extract)
		}
	}
	if load != "put it in datos/postgres/newobw/ then .\\ds.ps1 init" {
		t.Fatalf("load = %q", load)
	}
}

func TestSeedScriptsRefusesMissingValues(t *testing.T) {
	e := Engine{EdgeValues: map[string]string{"DEV_ADDR": "h:5432"}}
	t.Setenv("PATH", "")
	target := Target{AddressVar: "DEV_ADDR", Seed: &TargetSeed{Kind: "postgres", DatabaseVar: "DEV_DB", UserVar: "DEV_USER"}}
	if _, _, err := e.SeedScripts("db-canal", target); err == nil || !strings.Contains(err.Error(), "DEV_DB") {
		t.Fatalf("missing db/user must be refused: %v", err)
	}
}

func TestSeedValidate(t *testing.T) {
	bad := []TargetSeed{
		{Kind: "mysql", DatabaseVar: "D", UserVar: "U"},    // unknown kind
		{Kind: "postgres", DatabaseVar: "", UserVar: "U"},  // no database_var
		{Kind: "postgres", DatabaseVar: "D", UserVar: "U", Schemas: []string{"bad schema"}},
	}
	for _, s := range bad {
		if s.validate() == nil {
			t.Errorf("expected %+v to be rejected", s)
		}
	}
	if err := (TargetSeed{Kind: "postgres", DatabaseVar: "D", UserVar: "U"}).validate(); err != nil {
		t.Fatalf("valid seed rejected: %v", err)
	}
}
