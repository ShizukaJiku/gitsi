package provision

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestUserHubSetupPublishesIntoConfiguredLayout(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	home, repos := filepath.Join(root, "private hub"), filepath.Join(root, "bridge repositories")
	cfg := config.Default()
	var out bytes.Buffer
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &out}
	args := []string{"-home", home, "-repos-dir", repos}
	if err := setupHubForOS(t.Context(), env, append(args, "-dry-run"), "linux"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry run changed the hub directory: %v", err)
	}
	if cfg.Role != config.RoleEdge || !strings.Contains(out.String(), "Configure SSH") {
		t.Fatalf("dry run role %s, output %q", cfg.Role, out.String())
	}
	out.Reset()
	if err := setupHubForOS(t.Context(), env, args, "linux"); err != nil {
		t.Fatal(err)
	}
	saved, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Role != config.RoleHub || saved.Home != home || saved.ReposDir != repos {
		t.Fatalf("unexpected persisted layout %+v", saved)
	}
	lay := layout.ForHub(saved, root)
	for _, dir := range []string{lay.Home, lay.Repos, lay.Mailbox, lay.Jobs} {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Errorf("hub directory %q: %v", dir, err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := install.FileSHA256(self)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := install.FileSHA256(lay.Binary); err != nil || got != want {
		t.Errorf("published binary SHA256 = %q, expected %q, error %v", got, want, err)
	}
}

func TestUserHubSetupRejectsSSHFlagsAndReportsDirectoryFailures(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	cfg := config.Default()
	var out bytes.Buffer
	env := &module.Env{Config: cfg, Stdout: &out, Stderr: &out}
	if err := setupHubForOS(t.Context(), env, []string{"-edge-ip", "192.0.2.8", "-dry-run"}, "darwin"); err == nil || !strings.Contains(err.Error(), "unsupported flags: -edge-ip") {
		t.Fatalf("SSH-managed option returned %v", err)
	}
	blocked := filepath.Join(root, "blocked")
	if err := os.WriteFile(blocked, []byte("existing file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := setupHubForOS(t.Context(), env, []string{"-home", blocked}, "darwin"); err == nil {
		t.Fatal("setup succeeded with a file as the hub directory")
	}
	saved, err := config.Load()
	if err != nil || saved.Role != config.RoleEdge {
		t.Fatalf("failed setup persisted a hub role: %+v, %v", saved, err)
	}
}
