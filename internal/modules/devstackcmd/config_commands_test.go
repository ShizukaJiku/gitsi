package devstackcmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigCommandsImportWithoutDisplayingPrivateValues(t *testing.T) {
	work := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", work)
	t.Setenv("TEST_CONFIG_TOKEN", "")
	root := t.TempDir()
	manifest := filepath.Join(root, "devstack.yml")
	content := `{"x-devstack":{"version":1,"project":"shop","mode":"local","environments":{"local":{"private":"private.json"}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(manifest, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	env := &module.Env{Config: config.Default(), Stdout: &out, Stderr: &out}
	run := func(args ...string) error {
		return configValues(t.Context(), env, append(args, "--manifest", manifest))
	}
	if err := run("template", "--format", "env"); err != nil || out.Len() != 0 {
		t.Fatalf("template %q: %v", out.String(), err)
	}
	out.Reset()
	input := filepath.Join(root, "values.env")
	if err := os.WriteFile(input, []byte("TEST_CONFIG_TOKEN=fixture-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run("import", "--file", input); err != nil || !strings.Contains(out.String(), "Imported 1") {
		t.Fatalf("import %q: %v", out.String(), err)
	}
	if err := run("list"); err != nil || strings.Contains(out.String(), "fixture-secret") {
		t.Fatalf("list %q: %v", out.String(), err)
	}
	saved, err := os.ReadFile(filepath.Join(work, "shop", "private.json"))
	if err != nil || !strings.Contains(string(saved), "fixture-secret") {
		t.Fatalf("import did not persist the private value: %v", err)
	}
	env.JSON = true
	out.Reset()
	if err := run("list"); err != nil || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("JSON list %q: %v", out.String(), err)
	}
	out.Reset()
	if err := run("generated"); err != nil || strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("generated overrides %q: %v", out.String(), err)
	}
	if err := run("list", "--env", "missing"); err == nil || !strings.Contains(err.Error(), "unknown environment") {
		t.Fatalf("missing environment returned %v", err)
	}
}
