package provision

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestUninstallCommandValidationAndDryRun(t *testing.T) {
	var output bytes.Buffer
	cfg := config.Default()
	env := &module.Env{Config: cfg, Stdout: &output, Stderr: &output}
	m := mod{}
	if err := m.uninstallCmd(context.Background(), env, []string{"-unknown"}); err == nil {
		t.Fatal("unknown flags must be rejected")
	}
	if err := m.uninstallCmd(context.Background(), env, []string{"extra"}); err == nil || !strings.Contains(err.Error(), "usage: gitsi uninstall") {
		t.Fatalf("unexpected arguments error = %v", err)
	}
	output.Reset()
	if err := m.uninstallCmd(context.Background(), env, []string{"-dry-run"}); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	if !strings.Contains(output.String(), "would, on this machine") || !strings.Contains(output.String(), "It keeps: repos") {
		t.Fatalf("dry-run preview is incomplete: %s", output.String())
	}
}

func TestSetupHubForOSRejectsMalformedInvocation(t *testing.T) {
	env := &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	if err := setupHubForOS(context.Background(), env, []string{"-unknown"}, "linux"); err == nil {
		t.Fatal("unknown setup flag must be rejected")
	}
	if err := setupHubForOS(context.Background(), env, []string{"stray"}, "linux"); err == nil || !strings.Contains(err.Error(), "unexpected setup hub arguments") {
		t.Fatalf("unexpected positional argument error = %v", err)
	}
}
