package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
)

func TestRunHubManifestOnEdgeChecksExecPolicyBeforeCallingHub(t *testing.T) {
	manifest := writeRunContractManifest(t, "hub")
	env := runContractEnv()
	env.Config.Role = config.RoleEdge
	env.Transport = &hubFake{}
	env.Config.Policy.AllowExec = false

	err := New(nil).(mod).run(t.Context(), env, "status", false, false, []string{"--manifest", manifest})
	if err == nil || !strings.Contains(err.Error(), `the "exec" feature is disabled`) {
		t.Fatalf("status with exec disabled = %v", err)
	}
	if calls := env.Transport.(*hubFake).calls; len(calls) != 0 {
		t.Fatalf("hub was called before policy check: %v", calls)
	}
}

func TestRunHubManifestOnPairedEdgeDispatchesStatus(t *testing.T) {
	manifest := writeRunContractManifest(t, "hub")
	transport := &hubFake{ops: map[string]hubop.Handler{
		"devstack.status": answer(devstack.State{}),
	}}
	env, _, _ := edgeEnv(transport)

	if err := New(nil).(mod).run(t.Context(), env, "status", false, false, []string{"--manifest", manifest}); err != nil {
		t.Fatalf("paired edge status: %v", err)
	}
	if len(transport.calls) != 1 || transport.calls[0] != "devstack.status" {
		t.Fatalf("hub calls = %v", transport.calls)
	}
}

func TestRunHubUpRetainsPreviouslyAppliedRoots(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	manifest := devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub",
		Environments: map[string]devstack.Environment{"local": {Targets: map[string]devstack.Target{"api": {AddressVar: "API_ADDR", Port: 5432, Network: "private", Protocol: "tcp"}}}},
		Components:   map[string]devstack.Component{"api": {Kind: "virtual"}},
		Selections:   map[string][]string{"default": {"api"}},
	}
	manifestData, err := json.Marshal(map[string]devstack.Manifest{"x-devstack": manifest})
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(t.TempDir(), "devstack.yml")
	if err := os.WriteFile(manifestPath, manifestData, 0o600); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "shop")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "state.json"), []byte(`{"applied":{"environment":"local","requested":["api"]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := runContractEnv()
	env.Config.Role = config.RoleHub
	err = New(nil).(mod).run(t.Context(), env, "up", true, false, []string{"--manifest", manifestPath, "--service", "api"})
	if err == nil || !strings.Contains(err.Error(), "start this remote selection from the paired edge") {
		t.Fatalf("up with a previously applied remote root = %v", err)
	}
}
