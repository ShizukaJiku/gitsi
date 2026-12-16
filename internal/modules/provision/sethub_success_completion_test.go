package provision

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestSetupHubForWindowsCompletesWithInjectedMachine(t *testing.T) {
	root := t.TempDir()
	programData := filepath.Join(root, "ProgramData")
	home := filepath.Join(root, "user-home")
	for _, name := range []string{"HOME", "USERPROFILE", "ProgramData", "SystemRoot", "USERNAME"} {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ProgramData", programData)
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	t.Setenv("USERNAME", "builder")
	t.Setenv("PATH", "")

	configPath := filepath.Join(programData, "ssh", "sshd_config")
	sys := &fakeSystem{
		files:     map[string]string{configPath: stockSSHD},
		adminResp: "False",
	}
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &bytes.Buffer{}}
	err := setupHubForOSWith(t.Context(), env, []string{
		"-edge-ip", "192.0.2.7", "-public-key", "ssh-ed25519 AAAA edge", "-user", "builder",
		"-home", filepath.Join(home, "custom"), "-repos-dir", filepath.Join(home, "repos"),
	}, "windows", func() bool { return true }, sys)
	if err != nil {
		t.Fatal(err)
	}
	if env.Config.Role != config.RoleHub {
		t.Fatalf("role = %q, want hub", env.Config.Role)
	}
	saved, err := config.Load()
	if err != nil || saved.Role != config.RoleHub {
		t.Fatalf("saved config = %+v, %v", saved, err)
	}
	if _, err := os.Stat(filepath.Join(home, "custom")); err != nil {
		t.Fatalf("custom hub home not created: %v", err)
	}
	for _, want := range []string{"Done. This machine is now a hub.", "Allowed user: builder", "On the edge, run:", "Add this folder to it: " + filepath.Join(home, "custom")} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("completion output missing %q:\n%s", want, out.String())
		}
	}
	if len(sys.scripts) < 5 || len(sys.runs) == 0 {
		t.Fatalf("provisioning calls = %d PowerShell scripts, %d commands", len(sys.scripts), len(sys.runs))
	}
}

func TestSetupHubForWindowsReportsPublishAndConfigPersistenceFailures(t *testing.T) {
	t.Run("publish warning", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, "user-home")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("ProgramData", filepath.Join(root, "ProgramData"))
		t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
		t.Setenv("USERNAME", "builder")
		customHome := filepath.Join(home, "custom")
		oldPublish := publishHubSelf
		publishHubSelf = func(string, string) (string, error) { return "", errors.New("simulated publication failure") }
		t.Cleanup(func() { publishHubSelf = oldPublish })
		programData := os.Getenv("ProgramData")
		sys := &fakeSystem{files: map[string]string{filepath.Join(programData, "ssh", "sshd_config"): stockSSHD}, adminResp: "False"}
		var out bytes.Buffer
		env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &bytes.Buffer{}}
		err := setupHubForOSWith(t.Context(), env, []string{
			"-edge-ip", "192.0.2.7", "-public-key", "ssh-ed25519 AAAA edge", "-user", "builder", "-home", customHome,
		}, "windows", func() bool { return true }, sys)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "Warning: could not publish gitsi") {
			t.Fatalf("missing publish warning: %s", out.String())
		}
	})

	t.Run("invalid persisted config", func(t *testing.T) {
		root := t.TempDir()
		home := filepath.Join(root, "user-home")
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		t.Setenv("ProgramData", filepath.Join(root, "ProgramData"))
		t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
		t.Setenv("USERNAME", "builder")
		configDir := filepath.Join(home, ".gitsi")
		if err := os.MkdirAll(configDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		programData := os.Getenv("ProgramData")
		sys := &fakeSystem{files: map[string]string{filepath.Join(programData, "ssh", "sshd_config"): stockSSHD}, adminResp: "False"}
		env := &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
		err := setupHubForOSWith(t.Context(), env, []string{
			"-edge-ip", "192.0.2.7", "-public-key", "ssh-ed25519 AAAA edge", "-user", "builder",
		}, "windows", func() bool { return true }, sys)
		if err == nil || !strings.Contains(err.Error(), "invalid config") {
			t.Fatalf("invalid config persistence error = %v", err)
		}
		if len(sys.scripts) == 0 {
			t.Fatal("machine configuration did not complete before config persistence failed")
		}
	})
}

func TestSetupHubCommandAndPlatformNeutralHomeValidation(t *testing.T) {
	t.Run("registered command delegates and returns parse errors", func(t *testing.T) {
		env := &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
		if err := setupHubCmd(t.Context(), env, []string{"-unknown"}); err == nil {
			t.Fatal("setupHubCmd accepted an unknown flag")
		}
	})

	t.Run("relative home is rejected", func(t *testing.T) {
		root := t.TempDir()
		t.Setenv("HOME", root)
		t.Setenv("USERPROFILE", root)
		env := &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
		err := setupHubForOS(t.Context(), env, []string{"-home", "relative-hub", "-dry-run"}, "linux")
		if err == nil || !strings.Contains(err.Error(), "hub folders must be absolute") {
			t.Fatalf("relative hub home error = %v", err)
		}
		if env.Config.Role != config.RoleEdge {
			t.Fatalf("failed dry run changed role to %q", env.Config.Role)
		}
	})

	t.Run("missing user home is reported", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("USERPROFILE", "")
		env := &module.Env{Config: config.Default(), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}}
		err := setupHubForOS(t.Context(), env, []string{"-dry-run"}, "linux")
		if err == nil {
			t.Fatal("setup succeeded without a user home")
		}
	})
}
