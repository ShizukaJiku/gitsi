package devstackcmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigTemplateUsesOnlyMissingValuesAndDoesNotOverwriteFiles(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private template.json")
	values := map[string]bool{"MISSING": false, "PRESENT": true}
	if err := writeConfigTemplate(&module.Env{}, file, values); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var template map[string]any
	if err := json.Unmarshal(raw, &template); err != nil || len(template) != 1 {
		t.Fatalf("unexpected template %s: %v", raw, err)
	}
	if value, found := template["MISSING"]; !found || value != nil {
		t.Fatalf("missing setting has no null placeholder: %s", raw)
	}
	if _, err := devstack.ParseValues(raw); err == nil {
		t.Fatal("an unfilled template must not be accepted as private settings")
	}
	prepared := []byte(`{"MISSING":"configured"}`)
	if err := os.WriteFile(file, prepared, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeConfigTemplate(&module.Env{}, file, values); !errors.Is(err, os.ErrExist) {
		t.Fatalf("generating a template over an existing file returned %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != string(prepared) {
		t.Fatalf("existing configuration file was changed: %v", err)
	}
}
