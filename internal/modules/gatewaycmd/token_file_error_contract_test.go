package gatewaycmd

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestEdgeTrustRequiresReadableTokenFile(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:1")
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	var stderr bytes.Buffer
	env := &module.Env{Config: cfg, Stderr: &stderr, Stdout: &stderr}
	var run func(context.Context, *module.Env, []string) error
	for _, command := range New().Commands() {
		if command.Name == "edge" {
			run = command.Run
			break
		}
	}
	if run == nil {
		t.Fatal("edge command is not registered")
	}
	err := run(t.Context(), env, []string{"trust", "edge-1"})
	if err == nil || !strings.Contains(err.Error(), "provide -token-file") {
		t.Fatalf("edge trust without token file = %v", err)
	}
}
