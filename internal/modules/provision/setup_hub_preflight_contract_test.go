//go:build windows

package provision

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestSetupHubWindowsPreflightUsesDefaultsWithoutChangingMachine(t *testing.T) {
	t.Setenv("ProgramData", "")
	t.Setenv("SystemRoot", t.TempDir())
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &out}
	err := setupHubForOS(context.Background(), env, []string{
		"-dry-run", "-edge-ip", "not-an-ip", "-public-key", edPub, "-user", "other",
	}, "windows")
	if err == nil || !strings.Contains(err.Error(), "usage: gitsi setup hub") {
		t.Fatalf("invalid options should fail before provisioning: %v", err)
	}
	if err := setupHubForOS(context.Background(), env, nil, "windows"); err == nil || !strings.Contains(err.Error(), "gitsi setup edge") {
		t.Fatalf("without the edge's data it must say where to start: %v", err)
	}
	if strings.Contains(out.String(), "[dry-run]") {
		t.Fatalf("validation failure must not enter the provisioning plan: %s", out.String())
	}
	if env.Config.Role == config.RoleHub {
		t.Fatal("invalid preflight changed the role")
	}
}

func TestSetupHubWindowsRequiresElevationBeforeRunningAnySteps(t *testing.T) {
	if IsAdmin() {
		t.Skip("running elevated; avoid provisioning a real system")
	}
	programData, systemRoot := t.TempDir(), t.TempDir()
	t.Setenv("ProgramData", programData)
	t.Setenv("SystemRoot", systemRoot)
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &out}
	err := setupHubForOS(context.Background(), env, []string{
		"-edge-ip", "192.0.2.7", "-public-key", edPub, "-user", "gitsi-test-other",
	}, "windows")
	if err == nil || !strings.Contains(err.Error(), "needs administrator rights") {
		t.Fatalf("non-elevated setup error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(programData, "ssh", "sshd_config")); !os.IsNotExist(statErr) {
		t.Fatalf("sshd_config changed before elevation check: %v", statErr)
	}
}
