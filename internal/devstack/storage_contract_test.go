package devstack_test

import (
	"maps"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func TestPrivateStorageContract(t *testing.T) {
	manifest := devstack.Manifest{Environments: map[string]devstack.Environment{
		"dev":      {Private: "private/dev.json", Variables: map[string]string{"REGION": "default", "LANGUAGE": "es"}},
		"stage":    {Private: "private/stage.json"},
		"readonly": {},
	}}
	work := t.TempDir()
	open := func(env string) devstack.Engine { return devstack.Engine{Work: work, Env: env, Manifest: manifest} }
	const hub, edge = false, true
	save := func(side bool, values map[string]string) {
		t.Helper()
		if err := open("dev").UpdateValues(side, values); err != nil {
			t.Fatal(err)
		}
	}
	check := func(env string, expectedHub, expectedEdge map[string]string) {
		t.Helper()
		reader := open(env)
		if err := reader.LoadPrivate(); err != nil {
			t.Fatal(err)
		}
		if err := reader.LoadEdgeValues(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(reader.Private, expectedHub) || !maps.Equal(reader.EdgeValues, expectedEdge) {
			t.Fatalf("unexpected private configuration for %s", env)
		}
	}
	check("dev", map[string]string{"REGION": "default", "LANGUAGE": "es"}, nil)
	save(hub, map[string]string{"REGION": "west", "TOKEN": "initial"})
	save(edge, map[string]string{"TOKEN": "edge-only"})
	save(hub, map[string]string{"TOKEN": "rotated"})
	expectedHub := map[string]string{"REGION": "west", "LANGUAGE": "es", "TOKEN": "rotated"}
	expectedEdge := map[string]string{"TOKEN": "edge-only"}
	check("dev", expectedHub, expectedEdge)
	check("stage", nil, nil)
	for _, side := range []bool{edge, hub} {
		if err := open("dev").UpdateValues(side, map[string]string{"TOKEN": "rejected", "PATH": "invalid"}); err == nil {
			t.Fatal("reserved key accepted")
		}
		check("dev", expectedHub, expectedEdge)
	}
	for _, env := range []string{"unknown", "readonly"} {
		if err := open(env).UpdateValues(hub, map[string]string{"TOKEN": "rejected"}); err == nil {
			t.Errorf("unexpected write for %s", env)
		}
	}
}

func TestEdgePrecedenceContract(t *testing.T) {
	t.Setenv("LAB_TOKEN", "fallback")
	e := devstack.Engine{EdgeValues: map[string]string{}}
	if e.EdgeValue("LAB_TOKEN") != "fallback" {
		t.Fatal("missing key should use environment fallback")
	}
	for _, value := range []string{"configured", ""} {
		e.EdgeValues["LAB_TOKEN"] = value
		if e.EdgeValue("LAB_TOKEN") != value {
			t.Error("explicit value should take precedence, including an empty value")
		}
	}
}
