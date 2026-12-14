package devstackcmd

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestCheckoutAndDevelopValidateArgumentsBeforeIO(t *testing.T) {
	env := &module.Env{Stderr: &bytes.Buffer{}, Config: &config.Config{}}
	if err := checkout(context.Background(), env, nil); err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack checkout") {
		t.Fatalf("checkout without a service = %v", err)
	}
	if err := checkout(context.Background(), env, []string{"--unknown"}); err == nil {
		t.Fatal("unknown checkout option accepted")
	}
	if err := develop(context.Background(), env, "debug", []string{"unexpected"}); err == nil || !strings.Contains(err.Error(), "usage: gitsi devstack debug") {
		t.Fatalf("develop with a positional argument = %v", err)
	}
	if err := develop(context.Background(), env, "test", []string{"--unknown"}); err == nil {
		t.Fatal("unknown develop option accepted")
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "usage: gitsi devstack config"},
		{[]string{"unknown"}, "usage: gitsi devstack config"},
		{[]string{"list", "--file", "input.json"}, "use --file with config import"},
		{[]string{"list", "--out", "template.json"}, "use --file with config import and --out with config template"},
		{[]string{"list", "--format", "env"}, "--format applies to config template"},
	} {
		if err := configValues(context.Background(), env, tc.args); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("configValues(%v) = %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestWorkspaceUsesConfiguredAndRoleSpecificHomes(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", root)
	got, err := workspace(&module.Env{}, "shop", true)
	want, _ := filepath.Abs(filepath.Join(root, "shop"))
	if err != nil || got != want {
		t.Fatalf("configured workspace = %q, %v; want %q", got, err, want)
	}
	t.Setenv("GITSI_DEVSTACK_HOME", "")
	hub := &module.Env{Config: &config.Config{Role: config.RoleHub}}
	got, err = workspace(hub, "shop", true)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(got), "/devstack/shop") {
		t.Fatalf("hub workspace = %q, %v", got, err)
	}
	edge := &module.Env{Config: &config.Config{Role: config.RoleEdge}}
	if _, err := workspace(edge, "shop", true); err == nil {
		t.Fatal("hub workspace was resolved for an unconfigured edge")
	}
	got, err = workspace(&module.Env{}, "shop", false)
	if err != nil || !strings.HasSuffix(filepath.ToSlash(got), "/.gitsi/devstack/shop") {
		t.Fatalf("edge-local workspace = %q, %v", got, err)
	}
}
