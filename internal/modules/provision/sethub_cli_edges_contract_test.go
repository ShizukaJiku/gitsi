package provision

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestSetupHubForWindowsRejectsUnexpectedAndInvalidArguments(t *testing.T) {
	env := &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
	valid := []string{"-edge-ip", "192.0.2.7", "-public-key", "ssh-ed25519 AAAA edge", "-dry-run"}
	if err := setupHubForOS(t.Context(), env, append(valid, "extra"), "windows"); err == nil || !strings.Contains(err.Error(), "unexpected setup hub arguments") {
		t.Fatalf("unexpected positional argument error = %v", err)
	}
	if err := setupHubForOS(t.Context(), env, []string{"-edge-ip", "not-an-ip", "-public-key", "ssh-ed25519 AAAA edge", "-dry-run"}, "windows"); err == nil || !strings.Contains(err.Error(), "usage: gitsi setup hub") {
		t.Fatalf("invalid hub option error = %v", err)
	}
	if err := setupHubForOS(t.Context(), env, []string{"-public-key-file", filepath.Join(t.TempDir(), "missing.pub"), "-dry-run"}, "windows"); err == nil || !strings.Contains(err.Error(), "missing.pub") {
		t.Fatalf("missing public-key file error = %v", err)
	}
}

func TestSetupHubForWindowsDryRunReadsPublicKeyAndDoesNotPersist(t *testing.T) {
	root := t.TempDir()
	t.Setenv("ProgramData", filepath.Join(root, "program-data"))
	t.Setenv("SystemRoot", filepath.Join(root, "windows"))
	t.Setenv("USERNAME", "builder")
	keyFile := filepath.Join(root, "edge.pub")
	if err := os.WriteFile(keyFile, []byte("\nssh-ed25519 AAAA edge comment\nignored extra line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &bytes.Buffer{}}
	args := []string{"-edge-ip", "192.0.2.7", "-public-key-file", keyFile, "-user", "builder", "-dry-run"}
	if err := setupHubForOS(t.Context(), env, args, "windows"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "-dry-run mode") || !strings.Contains(out.String(), "DefaultShell") || !strings.Contains(out.String(), "Start-Service sshd") {
		t.Fatalf("dry-run output did not describe the setup: %q", out.String())
	}
	if env.Config.Role != config.RoleEdge {
		t.Fatalf("dry-run changed persisted role: %q", env.Config.Role)
	}
	configPath := filepath.Join(os.Getenv("ProgramData"), "ssh", "sshd_config")
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run created %q: %v", configPath, err)
	}
}
