package devstackcmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopDebugWritesIntelliJAttachForCurrentRepository(t *testing.T) {
	_, work := writeAppliedDevProject(t)
	serviceRepo := t.TempDir()
	gitInDir(t, serviceRepo, "init", "-q")
	gitInDir(t, serviceRepo, "config", "--local", "gitsi.devstackRepo", "orders")
	if err := os.Mkdir(filepath.Join(serviceRepo, ".idea"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(serviceRepo)

	cfg := config.Default()
	cfg.Role = config.RoleHub
	var stdout, stderr strings.Builder
	env := &module.Env{Config: cfg, Stdout: &stdout, Stderr: &stderr}
	old := runDevelopment
	t.Cleanup(func() { runDevelopment = old })
	runDevelopment = func(_ context.Context, engine devstack.Engine, request devstack.Development) (devstack.State, error) {
		if !sameDirectory(engine.Work, work) || request.Action != "debug" || request.Repository != "orders" || !sameDirectory(request.Worktree, serviceRepo) {
			t.Fatalf("debug request engine=%+v request=%+v", engine, request)
		}
		return devstack.State{Applied: &devstack.Plan{
			Environment: "dev",
			Services:    map[string]devstack.ServiceVersion{"api": {Branch: "topic", Commit: "deadbeef", DebugPort: 50321}},
		}}, nil
	}

	if err := develop(t.Context(), env, "debug", []string{"-project", "shop", "-service", "api", "-no-proxy"}); err != nil {
		t.Fatal(err)
	}
	configFile := filepath.Join(serviceRepo, ".idea", "runConfigurations", "Gitsi_shop_api.xml")
	if data, err := os.ReadFile(configFile); err != nil || !strings.Contains(string(data), `value="50321"`) {
		t.Fatalf("debug configuration = %q, error %v", data, err)
	}
	for _, want := range []string{"JVM debugger at 127.0.0.1:50321", filepath.Base(configFile)} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("debug output %q does not contain %q", stdout.String(), want)
		}
	}
}

func sameDirectory(a, b string) bool {
	left, leftErr := os.Stat(a)
	right, rightErr := os.Stat(b)
	return leftErr == nil && rightErr == nil && os.SameFile(left, right)
}

func gitInDir(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}
