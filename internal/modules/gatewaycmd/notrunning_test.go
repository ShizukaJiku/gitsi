package gatewaycmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// A gateway that is not running is a state, not an error: status says so and how to start it, logs reads the history file,
// and connection and target alone list (#54).
func TestGatewayCommandsWhenItIsNotRunning(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GITSI_GATEWAY_DIR", dir)
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:1")
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	var out strings.Builder
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &out}
	byName := map[string]module.Command{}
	for _, c := range (mod{}).Commands() {
		byName[c.Name] = c
	}

	if err := byName["status"].Run(context.Background(), env, nil); err != nil {
		t.Fatalf("status: %v", err)
	}
	if s := out.String(); !strings.Contains(s, `"running": false`) || !strings.Contains(s, "gitsi gateway up") || strings.Contains(s, "control.key") {
		t.Fatalf("status:\n%s", s)
	}

	line := `{"connection_id":"c1","event":"open","destination":"db","at":"2026-12-16T10:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "connections.log"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := byName["logs"].Run(context.Background(), env, nil); err != nil || !strings.Contains(out.String(), `"c1"`) {
		t.Fatalf("logs: %v\n%s", err, out.String())
	}

	for _, name := range []string{"connection", "target"} {
		out.Reset()
		err := byName[name].Run(context.Background(), env, nil)
		if err == nil || strings.Contains(out.String(), "usage:") || !strings.Contains(err.Error(), "gitsi gateway up") {
			t.Fatalf("%s alone must list, and say the gateway is not running: %v\n%s", name, err, out.String())
		}
	}
}
