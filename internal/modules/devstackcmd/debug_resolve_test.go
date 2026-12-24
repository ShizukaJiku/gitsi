package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopResolveReturnsCandidatesThenPinnedMirror(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GITSI_DEVSTACK_HOME", filepath.Join(root, "projects"))
	repos := filepath.Join(root, "repos")
	if err := os.Mkdir(repos, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := devstack.Exec(t.Context(), dir, nil, nil, append([]string{"git"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	mirror := filepath.Join(repos, "orders.git")
	tree := filepath.Join(root, "tree")
	runGit(root, "init", "--bare", "-b", "main", mirror)
	runGit(root, "init", "-b", "main", tree)
	runGit(tree, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "baseline")
	tip := runGit(tree, "rev-parse", "HEAD")
	runGit(tree, "push", mirror, "HEAD:refs/gitsi/mirror/main")

	for _, project := range []string{"demo", "shop"} {
		snapshot := filepath.Join(root, "projects", project, "snapshot")
		if err := os.MkdirAll(snapshot, 0o700); err != nil {
			t.Fatal(err)
		}
		state := `{"effective":"snapshot","applied":{"environment":"dev","components":[{"name":"api","kind":"service","repository":"orders"}]}}`
		if err := os.WriteFile(filepath.Join(filepath.Dir(snapshot), "state.json"), []byte(state), 0o600); err != nil {
			t.Fatal(err)
		}
		baseline := `{"Manifest":{"repositories":{"orders":{"branch":"main"}}}}`
		if err := os.WriteFile(filepath.Join(snapshot, ".build-sources.json"), []byte(baseline), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Default()
	cfg.Role, cfg.Home, cfg.ReposDir = config.RoleHub, root, repos
	env := &module.Env{Config: cfg}
	call := func(args debugArgs) debugResult {
		t.Helper()
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		value, err := developOp(t.Context(), env, raw, func(hubop.Event) {})
		result, ok := value.(debugResult)
		if err != nil || !ok {
			t.Fatalf("develop returned %+v, %v", value, err)
		}
		return result
	}
	args := debugArgs{Resolve: true, Repos: []string{"ORDERS"}, Edge: "dev@laptop"}
	want := []debugCandidate{{Project: "demo", Service: "api", Environment: "dev"}, {Project: "shop", Service: "api", Environment: "dev"}}
	if result := call(args); !reflect.DeepEqual(result.Candidates, want) {
		t.Fatalf("candidates %+v, want %+v", result.Candidates, want)
	}
	args.Project, args.Service = "shop", "api"
	result := call(args)
	if result.Project != "shop" || result.Service != "api" || result.Environment != "dev" ||
		result.Repo != "orders" || result.Branch != "main" || result.Mirror != tip {
		t.Fatalf("resolved %+v, expected mirror %s", result, tip)
	}
	args.Commits = []string{strings.Repeat("c", 40), tip} // the newest is only on the edge
	if result := call(args); result.Base != tip {
		t.Fatalf("base %q, want the newest commit the mirror has, %s", result.Base, tip)
	}
}
