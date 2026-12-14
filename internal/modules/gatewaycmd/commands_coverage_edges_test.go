package gatewaycmd

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestRunRejectsGatewayOptionsOutsideTheirCommands(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:1")
	hubEnv := gatewayTestEnv(config.RoleHub)
	edgeEnv := gatewayTestEnv(config.RoleEdge)
	missing := filepath.Join(t.TempDir(), "missing-key")

	tests := []struct {
		name string
		env  *module.Env
		def  definition
		args []string
		want string
	}{
		{"hub startup rejects edge credentials", hubEnv, commands[0], []string{"-id", "edge-1"}, "edge startup options"},
		{"trust rejects two credential sources", hubEnv, commands[6], []string{"trust", "edge-1", "-public-key-file", missing, "-token-file", missing}, "choose -public-key-file or -token-file"},
		{"trust reports missing public key", hubEnv, commands[6], []string{"trust", "edge-1", "-public-key-file", missing}, "read edge public key"},
		{"trust requires a token source", hubEnv, commands[6], []string{"trust", "edge-1"}, "provide -token-file"},
		{"public key only applies to trust", hubEnv, withFlag(commands[7], "-public-key-file"), []string{"list", "-public-key-file", missing}, "applies to edge trust"},
		{"token only applies to trust or startup", hubEnv, withFlag(commands[12], "-token-file"), []string{"-token-file", missing}, "applies to edge trust or edge startup"},
		{"edge profile only applies to hub listener", edgeEnv, commands[8], []string{"target-1", "-profile", "edge"}, "applies to a hub listener"},
		{"invalid loopback control address", hubEnv, commands[12], nil, "GITSI_GATEWAY_CONTROL"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			tt.env.Stderr = &output
			if tt.name == "invalid loopback control address" {
				t.Setenv("GITSI_GATEWAY_CONTROL", "localhost:9182")
			}
			err := run(context.Background(), tt.env, tt.def, tt.args)
			if err == nil || (!strings.Contains(err.Error(), tt.want) && !strings.Contains(output.String(), tt.want)) {
				t.Fatalf("run error = %v, output %q, want substring %q", err, output.String(), tt.want)
			}
		})
	}
}

func TestModuleName(t *testing.T) {
	if got := (mod{}).Name(); got != "gateway" {
		t.Fatalf("module name = %q", got)
	}
}

func withFlag(def definition, flag string) definition {
	def.flags = append(def.flags, flag)
	return def
}

func gatewayTestEnv(role config.Role) *module.Env {
	cfg := config.Default()
	cfg.Role = role
	var out bytes.Buffer
	return &module.Env{Config: cfg, Stderr: &out, Stdout: &out}
}
