package devstackcmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestRunInspectAndStatusForLocalManifest(t *testing.T) {
	manifest := writeRunContractManifest(t, "local")
	t.Setenv("GITSI_DEVSTACK_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &stdout, Stderr: &stderr, Quiet: true}
	m := New(nil).(mod)

	if err := m.run(t.Context(), env, "inspect", false, false, []string{"--manifest", manifest, "api"}); err != nil {
		t.Fatalf("inspect: %v (stderr %s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "api\nRequires:") {
		t.Fatalf("inspect output = %q", stdout.String())
	}

	stdout.Reset()
	if err := m.run(t.Context(), env, "status", false, false, []string{"--manifest", manifest}); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(stdout.String(), "No selection applied.") {
		t.Fatalf("status output = %q", stdout.String())
	}
}
