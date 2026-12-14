package devstack_test

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

// Each example replaces complete fields in a valid public manifest.
func readExample(t *testing.T, fields string) (devstack.Manifest, error) {
	t.Helper()
	const base = `{
 "project":"shop","version":1,"mode":"local",
 "compose":{"app":{"files":["compose.yml"]}},
 "components":{"api":{"group":"app","service":"api"}},
 "environments":{"dev":{}}
 }`
	var spec map[string]json.RawMessage
	for _, document := range []string{base, fields} {
		if err := json.Unmarshal([]byte(document), &spec); err != nil {
			t.Fatal(err)
		}
	}
	data, err := json.Marshal(map[string]any{"x-devstack": spec})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	// The fixture already contains normalized JSON. No external process is needed.
	model := func(context.Context, string, map[string]string, io.Reader, ...string) ([]byte, error) {
		return data, nil
	}
	return devstack.Read(t.Context(), model, path)
}

func TestManifestValidationContract(t *testing.T) {
	if _, err := readExample(t, "{}"); err != nil {
		t.Fatal(err)
	}
	for name, fields := range map[string]string{
		"unsupported version":            `{"version":2}`,
		"invalid project":                `{"project":"two words"}`,
		"unknown mode":                   `{"mode":"other"}`,
		"unknown field":                  `{"enviroments":{}}`,
		"outside project":                `{"files":["../shared.env"]}`,
		"absolute compose path":          `{"compose":{"app":{"files":["/compose.yml"]}}}`,
		"empty group":                    `{"compose":{"app":{"files":[]}}}`,
		"missing compose group":          `{"compose":{}}`,
		"duplicate service":              `{"components":{"first":{"group":"app","service":"api"},"second":{"group":"app","service":"api"}}}`,
		"unknown dependency":             `{"components":{"api":{"group":"app","service":"api","requires":["db"]}}}`,
		"invalid required key":           `{"components":{"api":{"group":"app","service":"api","required":["bad key"]}}}`,
		"virtual runtime":                `{"components":{"api":{"kind":"virtual","service":"api"}}}`,
		"virtual self reference":         `{"components":{"api":{"kind":"virtual","served_by":"api"}}}`,
		"empty selection":                `{"selections":{"default":[]}}`,
		"unknown selection member":       `{"selections":{"default":["db"]}}`,
		"unknown mandatory service":      `{"always":["db"]}`,
		"incomplete conflict":            `{"conflicts":[["api"]]}`,
		"unknown conflict member":        `{"conflicts":[["api","db"]]}`,
		"private path outside workspace": `{"environments":{"dev":{"private":"../local.json"}}}`,
		"unknown override group":         `{"environments":{"dev":{"overrides":{"other":["dev.yml"]}}}}`,
		"missing base":                   `{"environments":{"dev":{"extends":"base"}}}`,
		"inheritance cycle":              `{"environments":{"dev":{"extends":"test"},"test":{"extends":"dev"}}}`,
		"local without base":             `{"environments":{"dev":{"local":["api"]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := readExample(t, fields); err == nil {
				t.Error("invalid manifest accepted")
			}
		})
	}
}

func TestManifestInheritanceContract(t *testing.T) {
	m, err := readExample(t, `{
 "files":["README.md","compose.yml"],
 "environments":{
 "base":{"values":["base.env"],"private":"private/base.json","variables":{"REGION":"west","LANGUAGE":"es"}},
 "dev":{"extends":"base","variables":{"REGION":"east"},"overrides":{"app":["dev.yml"]}},
 "test":{"extends":"dev","private":"private/test.json","variables":{"DEBUG":"1"}}
 }
 }`)
	if err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]map[string]string{
		"base": {"REGION": "west", "LANGUAGE": "es"},
		"dev":  {"REGION": "east", "LANGUAGE": "es"},
		"test": {"REGION": "east", "LANGUAGE": "es", "DEBUG": "1"},
	} {
		e := devstack.Engine{Manifest: m, Work: t.TempDir(), Env: env}
		if err := e.LoadPrivate(); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(e.Private, want) {
			t.Errorf("unexpected effective variables for %s", env)
		}
	}
	files := m.ProjectFiles()
	slices.Sort(files)
	if !slices.Equal(files, []string{"README.md", "base.env", "compose.yml", "dev.yml"}) {
		t.Errorf("unexpected public project files %v", files)
	}
}
