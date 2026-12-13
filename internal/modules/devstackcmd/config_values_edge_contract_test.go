package devstackcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestConfigValuesListsEdgeStateWithoutPrivateValues(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	t.Setenv("GITSI_DEVSTACK_HOME", work)
	projectWork := filepath.Join(work, "shop")
	if err := os.MkdirAll(projectWork, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectWork, "edge-dev.json"), []byte(`{"DB_ADDR":"127.0.0.1:6379","TLS_NAME":"cache.example"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "devstack.yml")
	document := `{"x-devstack":{"version":1,"project":"shop","mode":"hub","environments":{"dev":{"private":"private.json","required":{"api":["APP_TOKEN","TLS_NAME"]},"targets":{"api":{"address_var":"DB_ADDR","protocol":"tcp","port":6379,"network":"app","consumers":["api"],"check":{"kind":"redis-tls","tls_name_var":"TLS_NAME"}}}}},"components":{"api":{"kind":"virtual"}},"selections":{"default":["api"]}}}`
	if err := os.WriteFile(manifest, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role = config.RoleEdge
	var output strings.Builder
	env := &module.Env{Config: cfg, Stdout: &output, Stderr: &output}
	if err := configValues(t.Context(), env, []string{"list", "--env", "dev", "--manifest", manifest}); err != nil {
		t.Fatal(err)
	}
	got := output.String()
	for _, want := range []string{"DB_ADDR", "TLS_NAME", "configured", "edge", "also needed on the hub"} {
		if !strings.Contains(got, want) {
			t.Errorf("edge config list %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "127.0.0.1:6379") || strings.Contains(got, "cache.example") {
		t.Fatalf("config list disclosed private values: %q", got)
	}

	output.Reset()
	env.JSON = true
	if err := configValues(t.Context(), env, []string{"list", "--env", "dev", "--manifest", manifest}); err != nil {
		t.Fatal(err)
	}
	if got := output.String(); !strings.Contains(got, `"DB_ADDR": true`) || !strings.Contains(got, `"TLS_NAME": true`) || strings.Contains(got, "127.0.0.1") {
		t.Fatalf("edge JSON config list = %q", got)
	}
}
