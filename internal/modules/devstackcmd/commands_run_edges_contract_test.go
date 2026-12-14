package devstackcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func writeRunContractManifest(t *testing.T, mode string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "devstack.yml")
	data := `{"x-devstack":{"version":1,"project":"shop","mode":"` + mode + `","environments":{"local":{}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func runContractEnv() *module.Env {
	return &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Quiet: true}
}

func TestCommandsRunRejectsInvalidInputsAndUnknownVerb(t *testing.T) {
	m := New(nil).(mod)
	if got := m.Name(); got != "devstack" {
		t.Fatalf("module name = %q", got)
	}
	env := runContractEnv()
	manifest := writeRunContractManifest(t, "local")
	base := []string{"--manifest", manifest}
	for _, tc := range []struct {
		verb string
		args []string
		want string
	}{
		{"inspect", base, "usage: gitsi devstack inspect"},
		{"status", append(append([]string{}, base...), "unexpected"), "unexpected operand"},
		{"status", append(append([]string{}, base...), "--env", "missing"), "unknown environment"},
		{"unknown", base, "unknown devstack command"},
	} {
		if err := m.run(t.Context(), env, tc.verb, true, true, tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("run(%q, %v) = %v, want %q", tc.verb, tc.args, err, tc.want)
		}
	}

	missing := filepath.Join(t.TempDir(), "missing.yml")
	if err := m.run(t.Context(), env, "status", false, false, []string{"--manifest", missing}); err == nil {
		t.Fatal("missing manifest succeeded")
	}
	malformed := filepath.Join(t.TempDir(), "bad.yml")
	if err := os.WriteFile(malformed, []byte("not a manifest"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.run(t.Context(), env, "status", false, false, []string{"--manifest", malformed}); err == nil {
		t.Fatal("malformed manifest succeeded")
	}
}

func TestHubModeOnEdgeRequiresPairingAndRejectsLocalWorktrees(t *testing.T) {
	m := New(nil).(mod)
	env := runContractEnv()
	manifest := writeRunContractManifest(t, "hub")
	args := []string{"--manifest", manifest}
	if err := m.run(t.Context(), env, "status", false, false, args); err == nil || !strings.Contains(err.Error(), "paired Gitsi hub") {
		t.Fatalf("unpaired edge status = %v", err)
	}
	args = append(append([]string{}, args...), "--worktree", "backend=checkout")
	if err := m.run(t.Context(), env, "plan", true, true, args); err == nil || !strings.Contains(err.Error(), "on the hub where the working copy lives") {
		t.Fatalf("edge worktree plan = %v", err)
	}
}
