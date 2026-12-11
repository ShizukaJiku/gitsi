package devstackcmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigTemplateUsesOnlyMissingValuesAndDoesNotOverwriteFiles(t *testing.T) {
	file := filepath.Join(t.TempDir(), "private template.json")
	values := map[string]bool{"MISSING": false, "PRESENT": true}
	if err := writeConfigTemplate(&module.Env{}, file, "json", values, nil); err != nil {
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
	if err := writeConfigTemplate(&module.Env{}, file, "json", values, nil); !errors.Is(err, os.ErrExist) {
		t.Fatalf("generating a template over an existing file returned %v", err)
	}
	if got, err := os.ReadFile(file); err != nil || string(got) != string(prepared) {
		t.Fatalf("existing configuration file was changed: %v", err)
	}
}

func TestConfigTemplateEnvFormatCommentsEachMissingKey(t *testing.T) {
	var out bytes.Buffer
	values := map[string]bool{"EBANK_DEV_ORACLE_ADDRESS": false, "EBANK_DEV_ORACLE_SERVICE": false, "DONE": true}
	help := map[string]string{"EBANK_DEV_ORACLE_ADDRESS": "real host:port, reachable over the VPN from the edge"}
	if err := writeConfigTemplate(&module.Env{Stdout: &out}, "", "env", values, help); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	want := "# real host:port, reachable over the VPN from the edge\nEBANK_DEV_ORACLE_ADDRESS=\nEBANK_DEV_ORACLE_SERVICE=\n"
	if got != want {
		t.Fatalf(".env template:\n got %q\nwant %q", got, want)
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

func TestConfigSetReadsTheValueFromInputAndNeverPrintsIt(t *testing.T) {
	work := t.TempDir()
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Project: "p", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {
		Targets: map[string]devstack.Target{"mq": {AddressVar: "MQ_ADDR"}},
	}}}}
	var out, errOut bytes.Buffer
	env := &module.Env{Stdin: strings.NewReader("s3cret!\r\n"), Stdout: &out, Stderr: &errOut}
	if err := setConfig(t.Context(), env, e, true, "", "MQ_ADDR"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(work, "edge-dev.json"))
	if err != nil || !strings.Contains(string(raw), `"MQ_ADDR": "s3cret!"`) {
		t.Fatalf("stored %q, %v", raw, err)
	}
	if strings.Contains(out.String()+errOut.String(), "s3cret") {
		t.Fatalf("the value reached the output: %q %q", out.String(), errOut.String())
	}
	env = &module.Env{Stdin: strings.NewReader("x\n"), Stdout: &out, Stderr: &errOut}
	e.Manifest.Environments["dev"] = devstack.Environment{Targets: e.Manifest.Environments["dev"].Targets, Required: map[string][]string{"app": {"PW"}}}
	if err := setConfig(t.Context(), env, e, true, "", "PW"); err == nil || !strings.Contains(err.Error(), "use --project") {
		t.Fatalf("a hub key on an edge without --project cannot be sent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(work, "edge-dev.json")); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(work, "edge-dev.json")); strings.Contains(string(raw), "PW") {
		t.Fatalf("nothing of the refused set may be written: %s", raw)
	}
	if err := setConfig(t.Context(), &module.Env{Stdin: strings.NewReader("\n"), Stdout: &out, Stderr: &errOut}, e, true, "", "MQ_ADDR"); err == nil {
		t.Fatal("an empty value must be refused")
	}
}

func TestWarnStaleOnlyWhenTheSourceChanged(t *testing.T) {
	for state, want := range map[string]bool{"stale": true, "current": false, "unknown": false, "": false} {
		var errOut bytes.Buffer
		warnStale(&module.Env{Stderr: &errOut}, state, "shop")
		if got := strings.Contains(errOut.String(), "devstack register"); got != want {
			t.Errorf("%q warned=%v", state, got)
		}
	}
}

// On an edge the hub is asked first: when it cannot take its values, nothing is written on this machine either.
func TestStoreValuesFromAnEdgeWritesNothingWhenTheHubFails(t *testing.T) {
	work := t.TempDir()
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Project: "p", Mode: "hub", Environments: map[string]devstack.Environment{"dev": {
		Targets:  map[string]devstack.Target{"mq": {AddressVar: "MQ_ADDR"}},
		Required: map[string][]string{"app": {"PW"}},
	}}}}
	env := &module.Env{Config: &config.Config{Policy: config.Policy{AllowExec: true}}, Stderr: io.Discard}
	err := storeValues(t.Context(), env, e, true, "p", map[string]string{"MQ_ADDR": "h:1", "PW": "x"})
	if err == nil || !strings.Contains(err.Error(), "nothing was written") {
		t.Fatalf("storeValues = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(work, "edge-dev.json")); statErr == nil {
		t.Fatal("the edge's own store must not be written when the hub failed")
	}
	if err := storeValues(t.Context(), env, e, true, "", map[string]string{"MQ_ADDR": "h:1"}); err != nil {
		t.Fatalf("an edge-only key needs no hub: %v", err)
	}
}
