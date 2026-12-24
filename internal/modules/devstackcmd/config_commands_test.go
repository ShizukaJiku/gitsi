package devstackcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigCommandsImportWithoutDisplayingPrivateValues(t *testing.T) {
	work := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", work)
	t.Setenv("TEST_CONFIG_TOKEN", "")
	root := t.TempDir()
	manifest := filepath.Join(root, "devstack.yml")
	content := `{"x-devstack":{"version":1,"project":"shop","mode":"local","environments":{"local":{"private":"private.json"}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(manifest, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &out}
	run := func(args ...string) error {
		return configValues(t.Context(), env, append(args, "--manifest", manifest))
	}
	if err := run("template", "--format", "env"); err != nil || out.Len() != 0 {
		t.Fatalf("template %q: %v", out.String(), err)
	}
	out.Reset()
	input := filepath.Join(root, "values.env")
	if err := os.WriteFile(input, []byte("TEST_CONFIG_TOKEN=fixture-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("import", "--file", input); err != nil || !strings.Contains(out.String(), "Imported 1") {
		t.Fatalf("import %q: %v", out.String(), err)
	}
	if err := run("list"); err != nil || strings.Contains(out.String(), "fixture-secret") {
		t.Fatalf("list %q: %v", out.String(), err)
	}
	saved, err := os.ReadFile(filepath.Join(work, "shop", "private.json"))
	if err != nil || !strings.Contains(string(saved), "fixture-secret") {
		t.Fatalf("import did not persist the private value: %v", err)
	}
	env.JSON = true
	out.Reset()
	if err := run("list"); err != nil || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("JSON list %q: %v", out.String(), err)
	}
	out.Reset()
	if err := run("generated"); err != nil || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("generated overrides %q: %v", out.String(), err)
	}
	if err := run("list", "--env", "missing"); err == nil || !strings.Contains(err.Error(), "unknown environment") {
		t.Fatalf("missing environment returned %v", err)
	}
}

func TestEdgeConfigImportSplitsValuesByConsumer(t *testing.T) {
	work := t.TempDir()
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{
		Project: "shop", Mode: "hub",
		Environments: map[string]devstack.Environment{"dev": {
			Required: map[string][]string{"api": {"APP_TOKEN", "TLS_NAME"}},
			Targets: map[string]devstack.Target{"db": {
				AddressVar: "DB_ADDR",
				Check:      &devstack.TargetCheck{Kind: "redis-tls", TLSNameVar: "TLS_NAME"},
			}},
		}},
	}}
	var sent request
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.setvalues": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			if err := json.Unmarshal(raw, &sent); err != nil {
				return nil, err
			}
			return map[string]int{"stored": len(sent.Values)}, nil
		},
	}}
	env, out, stderr := edgeEnv(hub)
	env.Config.Policy.Audit = false
	env.JSON = true
	env.Stdin = strings.NewReader("APP_TOKEN=test-token\nTLS_NAME=db.test\nDB_ADDR=127.0.0.1:1234\n")
	if err := importConfig(t.Context(), env, e, true, "shop", ""); err != nil {
		t.Fatal(err)
	}
	if sent.Project != "shop" || sent.Environment != "dev" ||
		!maps.Equal(sent.Values, map[string]string{"APP_TOKEN": "test-token", "TLS_NAME": "db.test"}) {
		t.Fatal("the hub received an incorrect set of values")
	}
	if err := e.LoadEdgeValues(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(e.EdgeValues, map[string]string{"DB_ADDR": "127.0.0.1:1234", "TLS_NAME": "db.test"}) {
		t.Fatal("the edge stored an incorrect set of values")
	}
	if !strings.Contains(out.String(), `"imported": 3`) || strings.Contains(out.String()+stderr.String(), "test-token") {
		t.Fatal("import output did not report the count safely")
	}
}

func TestEdgeConfigImportReportsPartialFailureIfLocalStoreCannotBeWritten(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "workspace")
	if err := os.WriteFile(blocked, []byte("existing file"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := devstack.Engine{Work: blocked, Env: "dev", Manifest: devstack.Manifest{
		Project: "shop", Mode: "hub",
		Environments: map[string]devstack.Environment{"dev": {
			Targets: map[string]devstack.Target{"db": {AddressVar: "DB_ADDR"}},
		}},
	}}
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.setvalues": answer(map[string]int{"stored": 1}),
	}}
	env, out, _ := edgeEnv(hub)
	env.Config.Policy.Audit = false
	env.Stdin = strings.NewReader("APP_TOKEN=fixture-token\nDB_ADDR=127.0.0.1:1234\n")
	if err := importConfig(t.Context(), env, e, true, "shop", ""); err == nil ||
		!strings.Contains(err.Error(), "the hub's values were stored but this machine's were not") {
		t.Fatalf("import returned %v", err)
	}
	if !slices.Equal(hub.calls, []string{"devstack.setvalues"}) || out.Len() != 0 {
		t.Fatalf("hub calls %v, stdout %q", hub.calls, out.String())
	}
	if raw, err := os.ReadFile(blocked); err != nil || string(raw) != "existing file" {
		t.Fatalf("failed import replaced workspace blocker: %v", err)
	}
}

func TestEdgeDoctorImportsOnlyMissingValuesAndRechecks(t *testing.T) {
	work := t.TempDir()
	from := filepath.Join(work, "repair.env")
	if err := os.WriteFile(from, []byte("APP_TOKEN=fixture-value\nUNRELATED=leave-alone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := devstack.Engine{Work: work, Env: "dev", Manifest: devstack.Manifest{Project: "shop", Mode: "hub",
		Environments: map[string]devstack.Environment{"dev": {Required: map[string][]string{"api": {"APP_TOKEN"}}}},
	}}
	fixed := false
	hub := &hubFake{ops: map[string]hubop.Handler{
		"devstack.doctor": func(context.Context, json.RawMessage, func(hubop.Event)) (any, error) {
			if fixed {
				return map[string][]devstack.Finding{"findings": nil}, nil
			}
			return map[string][]devstack.Finding{"findings": {
				{Side: "hub", Level: "blocking", Subject: "api", Key: "APP_TOKEN", Message: "required"},
			}}, nil
		},
		"devstack.setvalues": func(_ context.Context, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
			var req request
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			fixed = len(req.Values) == 1 && req.Values["APP_TOKEN"] == "fixture-value"
			if !fixed {
				t.Fatal("doctor submitted an incorrect set of values")
			}
			return map[string]int{"stored": 1}, nil
		},
	}}
	env, _, stderr := edgeEnv(hub)
	env.Config.Policy.Audit = false
	env.Stdin = strings.NewReader("")
	const revision = "0123456789abcdef"
	req := request{Project: "shop", Environment: "dev", Revision: revision}
	findings, err := checkEdge(t.Context(), env, &e, devstack.Plan{}, req, revision, "", fixMode{file: from})
	if err != nil || len(findings) != 0 || !fixed {
		t.Fatalf("doctor recheck returned %+v, error %v", findings, err)
	}
	if !slices.Equal(hub.calls, []string{"devstack.doctor", "devstack.setvalues", "devstack.doctor"}) {
		t.Fatalf("operation sequence %v", hub.calls)
	}
	if !strings.Contains(stderr.String(), "1 of 1 value(s)") || strings.Contains(stderr.String(), "fixture-value") {
		t.Fatalf("doctor diagnostics %q", stderr.String())
	}
}
