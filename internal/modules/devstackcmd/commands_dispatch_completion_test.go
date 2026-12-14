package devstackcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestRunRejectsFlagAndInvalidSelection(t *testing.T) {
	m := New(nil).(mod)
	env := runContractEnv()
	manifest := writeRunContractManifest(t, "local")

	if err := m.run(t.Context(), env, "status", false, false, []string{"--unknown"}); err == nil {
		t.Fatal("unknown flag succeeded")
	}
	if err := m.run(t.Context(), env, "status", false, false, []string{"--project", "../unsafe"}); err == nil || !strings.Contains(err.Error(), "use --project") {
		t.Fatalf("unsafe project selection error = %v", err)
	}
	if err := m.run(t.Context(), env, "status", true, false, []string{"--manifest", manifest, "--service", "missing"}); err == nil || !strings.Contains(err.Error(), "unknown service or selection") {
		t.Fatalf("unknown service error = %v", err)
	}
}

func TestRunInspectJSONAndInvalidComponent(t *testing.T) {
	m := New(nil).(mod)
	manifest := writeRunContractManifest(t, "local")
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &bytes.Buffer{}, Quiet: true}
	args := []string{"--manifest", manifest, "--json", "api"}
	if err := m.run(t.Context(), env, "inspect", false, true, args); err != nil {
		t.Fatalf("inspect json: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["name"] != "api" {
		t.Fatalf("inspect JSON %q, parse error %v", out.String(), err)
	}
	if err := m.run(t.Context(), env, "inspect", false, false, []string{"--manifest", manifest, "missing"}); err == nil || !strings.Contains(err.Error(), "unknown component") {
		t.Fatalf("unknown component error = %v", err)
	}
}

func TestRunHubStatusUsesHubLayout(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	manifest := writeRunContractManifest(t, "hub")
	env := runContractEnv()
	env.Config.Role = config.RoleHub
	if err := New(nil).(mod).run(t.Context(), env, "status", false, false, []string{"--manifest", manifest}); err != nil {
		t.Fatalf("hub status: %v", err)
	}
}

func TestRunPlanForVirtualLocalManifest(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	manifest := writeRunContractManifest(t, "local")
	env := runContractEnv()
	if err := New(nil).(mod).run(t.Context(), env, "plan", true, true, []string{"--manifest", manifest, "--service", "api"}); err != nil {
		t.Fatalf("local virtual plan: %v (stderr %s)", err, env.Stderr.(*bytes.Buffer).String())
	}
}

func TestRunStopForVirtualLocalManifest(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	manifest := writeRunContractManifest(t, "local")
	env := runContractEnv()
	if err := New(nil).(mod).run(t.Context(), env, "stop", true, false, []string{"--manifest", manifest, "--service", "api"}); err != nil {
		t.Fatalf("stop virtual selection: %v", err)
	}
}

func TestRunUpForVirtualLocalManifest(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	manifest := writeRunContractManifest(t, "local")
	env := runContractEnv()
	if err := New(nil).(mod).run(t.Context(), env, "up", true, false, []string{"--manifest", manifest, "--service", "api"}); err != nil {
		t.Fatalf("up virtual selection: %v", err)
	}
}

func TestRunPropagatesInvalidSavedStateAcrossReadOperations(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := writeRunContractManifest(t, "local")
	for _, verb := range []string{"status", "plan", "stop"} {
		t.Run(verb, func(t *testing.T) {
			env := runContractEnv()
			args := []string{"--manifest", manifest}
			if verb == "plan" || verb == "stop" {
				args = append(args, "--service", "api")
			}
			if err := New(nil).(mod).run(t.Context(), env, verb, verb == "plan" || verb == "stop", false, args); err == nil {
				t.Fatal("invalid state was ignored")
			}
		})
	}
}

func TestRunHubUpWithUnrelatedTarget(t *testing.T) {
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	manifest := devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub",
		Environments: map[string]devstack.Environment{"local": {Targets: map[string]devstack.Target{"api": {AddressVar: "API_ADDR", Port: 5432, Network: "private", Protocol: "tcp"}}}},
		Components:   map[string]devstack.Component{"api": {Kind: "virtual"}}, Selections: map[string][]string{"default": {"api"}},
	}
	data, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	env := runContractEnv()
	env.Config.Role = config.RoleHub
	err = New(nil).(mod).run(t.Context(), env, "up", true, false, []string{"--manifest", path, "--service", "api"})
	if err == nil || !strings.Contains(err.Error(), "start this remote selection from the paired edge") {
		t.Fatalf("hub remote up error = %v", err)
	}
}

func TestRunRejectsRegisteredManifestForDifferentProject(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	work := filepath.Join(root, "shop")
	manifest := devstack.Manifest{
		Version: 1, Project: "other", Mode: "hub",
		Environments: map[string]devstack.Environment{"local": {}},
		Components:   map[string]devstack.Component{"api": {Kind: "virtual"}},
		Selections:   map[string][]string{"default": {"api"}},
	}
	data, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := devstack.RegisterProject(work, path, manifest); err != nil {
		t.Fatal(err)
	}
	env := runContractEnv()
	env.Config.Role = config.RoleHub
	err = New(nil).(mod).run(t.Context(), env, "status", false, false, []string{"--project", "shop"})
	if err == nil || !strings.Contains(err.Error(), "registered manifest does not match") {
		t.Fatalf("registered project mismatch error = %v", err)
	}
}
