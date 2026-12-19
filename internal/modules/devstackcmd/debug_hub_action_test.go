package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func TestDevelopOpUndoReachesAppliedServiceAndReportsMissingPreviousDeployment(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, "projects")
	repos := filepath.Join(root, "repos")
	work := filepath.Join(projects, "shop")
	snapshot := filepath.Join(work, "snapshot")
	for _, dir := range []string{snapshot, repos} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GITSI_DEVSTACK_HOME", projects)
	t.Setenv("DOCKER_CONFIG", filepath.Join(root, "docker-config"))

	runGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := devstack.Exec(t.Context(), dir, nil, nil, append([]string{"git"}, args...)...)
		if err != nil {
			t.Fatalf("git %s: %v", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out))
	}
	mirror := filepath.Join(repos, "orders.git")
	tree := filepath.Join(root, "tree")
	runGit(root, "init", "--bare", "-b", "main", mirror)
	runGit(root, "init", "-b", "main", tree)
	runGit(tree, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "baseline")
	runGit(tree, "push", mirror, "HEAD:refs/gitsi/mirror/main")

	state := `{"effective":"snapshot","applied":{"environment":"dev","components":[{"name":"api","kind":"service","repository":"orders","compose":"sample/api"}]}}`
	if err := os.WriteFile(filepath.Join(work, "state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	baseline := `{"Manifest":{"project":"shop","repositories":{"orders":{"branch":"main"}},"components":{"api":{"kind":"service","repo":"orders","group":"sample","service":"api","build":{"command":["build"]}}}}}`
	if err := os.WriteFile(filepath.Join(snapshot, ".build-sources.json"), []byte(baseline), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(snapshot, "sample.json"), []byte(`{"services":{"api":{"image":"fixture/api"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Role, cfg.Home, cfg.ReposDir = config.RoleHub, root, repos
	raw, err := json.Marshal(debugArgs{Action: "undo", Project: "shop", Service: "api", Repos: []string{"orders"}, Edge: "dev@laptop", NoProxy: true})
	if err != nil {
		t.Fatal(err)
	}
	_, err = developOp(t.Context(), &module.Env{Config: cfg}, raw, func(hubop.Event) {})
	if err == nil || !strings.Contains(err.Error(), "has no previous deployment in this profile") {
		t.Fatalf("undo without a previous deployment = %v", err)
	}

	// the patch is consumed, also when applying it fails: it is not something the hub's user was sent
	lay, err := (&module.Env{Config: cfg}).HubLayout(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	store := &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}
	item, err := store.Add(mailbox.Inbox, mailbox.File, patchName, strings.NewReader("not a diff\n"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(debugArgs{Action: "debug", Project: "shop", Service: "api", Repos: []string{"orders"}, Edge: "dev@laptop",
		NoProxy: true, Base: runGit(tree, "rev-parse", "HEAD"), Patch: item.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = developOp(t.Context(), &module.Env{Config: cfg}, raw, func(hubop.Event) {}); err == nil {
		t.Fatal("a broken patch must fail")
	}
	if left, err := store.List(mailbox.Inbox); err != nil || len(left) != 0 {
		t.Fatalf("the patch stays in the inbox: %v %v", left, err)
	}
}
