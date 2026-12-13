package devstackcmd

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestChooseOneReportsEveryNonInteractiveMode(t *testing.T) {
	labels := []string{"shop/api", "billing/worker"}
	for name, env := range map[string]*module.Env{
		"nil stdin":    {},
		"json mode":    {JSON: true, Stdin: strings.NewReader("1\n")},
		"reader stdin": {Stdin: strings.NewReader("1\n")},
		"file stdin":   {Stdin: nonTerminalFile(t)},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := chooseOne(env, labels)
			if err == nil || !strings.Contains(err.Error(), strings.Join(labels, ", ")) {
				t.Fatalf("chooseOne error = %v", err)
			}
		})
	}
}

func nonTerminalFile(t *testing.T) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestUseSessionDockerConfigCopiesIntoConfiguredHubHome(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("session Docker config is only used on Windows")
	}
	home := t.TempDir()
	t.Setenv("USERPROFILE", home)
	t.Setenv("DOCKER_CONFIG", "")
	configuredHome := filepath.Join(home, "isolated-gitsi-home")
	env := &module.Env{Config: &config.Config{Home: configuredHome}}
	if err := useSessionDockerConfig(env); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(configuredHome, "docker-ssh")
	if got := os.Getenv("DOCKER_CONFIG"); got != want {
		t.Fatalf("DOCKER_CONFIG = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(want, "config.json")); err != nil {
		t.Fatalf("session Docker config was not written: %v", err)
	}
}
