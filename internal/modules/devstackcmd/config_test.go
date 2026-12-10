package devstackcmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

func TestImportRefusesKeysOfTheOtherSideAndWritesNothing(t *testing.T) {
	m := devstack.Manifest{Mode: "hub", Environments: map[string]devstack.Environment{"dev": {
		Targets:  map[string]devstack.Target{"mq": {AddressVar: "MQ_ADDR", Check: &devstack.TargetCheck{Kind: "redis-tls", TLSNameVar: "TLS"}}},
		Required: map[string][]string{"app": {"APP_PASSWORD", "TLS"}},
	}}}
	values := map[string]string{"MQ_ADDR": "h:1", "APP_PASSWORD": "x", "TLS": "n", "UNKNOWN": "y"}
	if err := checkScope(m, "dev", true, values); err == nil || !strings.Contains(err.Error(), "APP_PASSWORD") ||
		strings.Contains(err.Error(), "MQ_ADDR") || strings.Contains(err.Error(), "TLS") || !strings.Contains(err.Error(), "belong(s) to the hub") {
		t.Fatalf("edge import = %v", err)
	}
	if err := checkScope(m, "dev", false, values); err == nil || !strings.Contains(err.Error(), "MQ_ADDR") || strings.Contains(err.Error(), "APP_PASSWORD") {
		t.Fatalf("hub import = %v", err)
	}
	delete(values, "MQ_ADDR")
	if err := checkScope(m, "dev", false, values); err != nil {
		t.Fatalf("hub keys, a shared key and an unscoped one must pass: %v", err)
	}
	m.Mode = "local"
	if err := checkScope(m, "dev", false, map[string]string{"MQ_ADDR": "h:1"}); err != nil {
		t.Fatalf("local mode has one store: %v", err)
	}
}
