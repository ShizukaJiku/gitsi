package devstackcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestLocalDevstackCommandsUseManifestSelectionsAndReportPersistedState(t *testing.T) {
	work := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", work)
	file := filepath.Join(t.TempDir(), "devstack.yml")
	const manifest = `{"x-devstack":{"version":1,"project":"shop","mode":"local","environments":{"local":{}},"components":{"api":{"kind":"virtual","requires":["db"]},"db":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(file, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &stdout, Stderr: &stderr, Quiet: true}
	cmds := New(nil).Commands()
	run := func(name string, args ...string) error {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		for _, command := range cmds {
			if command.Name == name && command.Group == "devstack" {
				return command.Run(t.Context(), env, append(args, "--manifest", file))
			}
		}
		t.Fatalf("unknown test command %s", name)
		return nil
	}
	if err := run("inspect", "api"); err != nil || !strings.Contains(stdout.String(), "Requires: db") {
		t.Fatalf("inspect returned %v, stdout %q", err, stdout.String())
	}
	if err := run("plan", "--json"); err != nil {
		t.Fatal(err)
	}
	var plan devstack.Plan
	if err := json.Unmarshal(stdout.Bytes(), &plan); err != nil || !slices.Equal(plan.Requested, []string{"api"}) ||
		len(plan.Components) != 2 || plan.Components[0].Name != "db" || plan.Components[1].Name != "api" {
		t.Fatalf("unexpected plan %q: %v", stdout.String(), err)
	}
	if _, err := os.Stat(filepath.Join(work, "shop", "state.json")); !os.IsNotExist(err) {
		t.Fatalf("preview wrote an applied selection: %v", err)
	}
	if err := run("status"); err != nil || !strings.Contains(stdout.String(), "No selection applied") {
		t.Fatalf("empty status returned %v: %q", err, stdout.String())
	}
	if err := run("stop"); err != nil || !strings.Contains(stdout.String(), "No selection applied") {
		t.Fatalf("empty stop returned %v: %q", err, stdout.String())
	}
	saved := devstack.State{Applied: &plan, Stage: "routing", Failure: "fixture failure"}
	raw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "shop", "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("status"); err != nil || !strings.Contains(stdout.String(), "Stage: routing") ||
		!strings.Contains(stdout.String(), "fixture failure") {
		t.Fatalf("applied status returned %v: %q", err, stdout.String())
	}
	saved = devstack.State{Applied: &plan, Off: []string{"db"}, Without: []string{"db"}}
	if raw, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "shop", "state.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("plan"); err != nil || strings.Count(stdout.String()+stderr.String(), "Left off, as it was stopped: db.") != 1 {
		t.Fatalf("plan must say what stop -force left off: %v %q %q", err, stdout.String(), stderr.String())
	}
	if err := run("plan", "--service", "unknown"); err == nil || !strings.Contains(err.Error(), "unknown service or selection") {
		t.Fatalf("unknown selection returned %v", err)
	}
}
