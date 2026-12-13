package gatewaycmd

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestGatewayCommandsValidateArgumentsBeforeContactingRuntime(t *testing.T) {
	t.Setenv("GITSI_GATEWAY_DIR", t.TempDir())
	t.Setenv("GITSI_GATEWAY_CONTROL", "127.0.0.1:1")
	for _, tc := range []struct {
		name  string
		role  config.Role
		args  []string
		want  string
		usage bool
	}{
		{name: "extra status argument", args: []string{"status", "extra"}, want: "usage: gitsi gateway status", usage: true},
		{name: "revision zero", args: []string{"revision", "show", "0"}, want: "usage: gitsi gateway revision", usage: true},
		{name: "hub startup edge flags", args: []string{"up", "-id", "edge1"}, want: "edge startup options", usage: true},
		{name: "two trust credentials", args: []string{"edge", "trust", "edge1", "-public-key-file", "key", "-token-file", "token"}, want: "choose -public-key-file or -token-file", usage: true},
		{name: "unrelated flag", args: []string{"edge", "show", "edge1", "-token-file", "token"}, want: "applies to edge trust", usage: true},
		{name: "edge check profile", role: config.RoleEdge, args: []string{"check", "api", "-profile", "local"}, want: "applies to a hub listener", usage: true},
		{name: "missing public key", args: []string{"edge", "trust", "edge1", "-public-key-file", filepath.Join(t.TempDir(), "missing")}, want: "read edge public key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Default()
			cfg.Role = config.RoleHub
			if tc.role != "" {
				cfg.Role = tc.role
			}
			var out bytes.Buffer
			env := &module.Env{Config: cfg, Stderr: &out, Stdout: &out}
			for _, cmd := range New().Commands() {
				if cmd.Name != tc.args[0] {
					continue
				}
				err := cmd.Run(t.Context(), env, tc.args[1:])
				if tc.usage {
					var exit *module.ExitError
					if !errors.As(err, &exit) || exit.Code != 2 || !strings.Contains(out.String(), tc.want) {
						t.Fatalf("command returned %v, output %q", err, out.String())
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("command returned %v, want %q", err, tc.want)
				}
				return
			}
			t.Fatalf("unregistered command %q", tc.args[0])
		})
	}
}
