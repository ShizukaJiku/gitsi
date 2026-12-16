package gatewaycmd

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestCommandFlagsAreParsedBeforeControlCall(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:1")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "listener flags", args: []string{"listener", "add", "api", "-port", "8080", "-network", "127.0.0.0/24", "-consumer", "web", "-edge-only"}},
		{name: "profile flags", args: []string{"profile", "set", "api", "edge", "-address", "127.0.0.1:8080", "-edge", "east", "-target", "db", "-revision", "7"}},
		{name: "check profile flag", args: []string{"check", "api", "-profile", "edge"}},
		{name: "connection filter flag", args: []string{"logs", "-connection", "conn-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Role = config.RoleHub
			var output bytes.Buffer
			env := &module.Env{Config: cfg, Stderr: &output, Stdout: &output}
			for _, command := range New().Commands() {
				if command.Name != tc.args[0] {
					continue
				}
				err := command.Run(t.Context(), env, tc.args[1:])
				if tc.args[0] == "logs" { // the history file is read without the process
					if err != nil {
						t.Fatalf("logs without a running gateway: %v", err)
					}
					return
				}
				if !errors.Is(err, gateway.ErrNotRunning) {
					t.Fatalf("command result = %v, want the gateway not running, after parsing", err)
				}
				return
			}
			t.Fatalf("command %q is not registered", tc.args[0])
		})
	}
}

func TestEdgeStartupReportsTokenReadFailure(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:9327")
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	env := &module.Env{Config: cfg}
	missing := filepath.Join(t.TempDir(), "missing-token")
	for _, command := range New().Commands() {
		if command.Name != "up" {
			continue
		}
		err := command.Run(t.Context(), env, []string{"-id", "edge-one", "-token-file", missing})
		if err == nil || !strings.Contains(err.Error(), "missing-token") {
			t.Fatalf("edge startup error = %v", err)
		}
		return
	}
	t.Fatal("up command is not registered")
}
