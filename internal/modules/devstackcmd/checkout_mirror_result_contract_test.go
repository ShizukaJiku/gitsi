package devstackcmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
)

func TestCheckoutCreatesAndReportsEditableCopyFromHubMirror(t *testing.T) {
	root := t.TempDir()
	env := checkoutEnv(t)
	env.Config.Home = root
	env.Config.ReposDir = filepath.Join(root, "repos")
	mirror := filepath.Join(env.Config.ReposDir, "orders.git")
	if err := os.MkdirAll(env.Config.ReposDir, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) string {
		t.Helper()
		out, err := devstack.Exec(t.Context(), dir, nil, nil, append([]string{"git"}, args...)...)
		if err != nil {
			t.Fatalf("git %s: %v", strings.Join(args, " "), err)
		}
		return strings.TrimSpace(string(out))
	}
	runGit(root, "init", "--bare", "-b", "main", mirror)
	working := filepath.Join(root, "source")
	if err := os.MkdirAll(working, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(working, "init", "-b", "main")
	runGit(working, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "--allow-empty", "-m", "baseline")
	commit := runGit(working, "rev-parse", "HEAD")
	runGit(working, "push", mirror, "HEAD:refs/gitsi/mirror/main")

	manifest := devstack.Manifest{
		Version: 1, Project: "shop", Mode: "hub", Compose: checkoutCompose(),
		Environments: map[string]devstack.Environment{"dev": {}},
		Repositories: map[string]devstack.Repository{"orders": {Origin: "https://example.invalid/orders.git", Branch: "main"}},
		Components: map[string]devstack.Component{
			"api": {Kind: "service", Group: "g", Service: "api", Repo: "orders", Image: "api:local", Build: &devstack.Build{Command: []string{"echo"}}},
		},
	}
	file := writeCheckoutManifest(t, manifest)
	for _, jsonOutput := range []bool{true, false} {
		dest := filepath.Join(root, map[bool]string{true: "json-copy", false: "text-copy"}[jsonOutput])
		var output strings.Builder
		env.JSON, env.Stdout = jsonOutput, &output
		if err := checkout(t.Context(), env, []string{"--manifest", file, "--service", "api", "--path", dest}); err != nil {
			t.Fatal(err)
		}
		if jsonOutput {
			var result devstack.EditableCheckout
			if err := json.Unmarshal([]byte(output.String()), &result); err != nil || result.Path != dest || result.Repository != "orders" || result.Branch != "main" || result.Commit != commit {
				t.Fatalf("checkout JSON = %q, parsed %+v, error %v", output.String(), result, err)
			}
		} else if strings.TrimSpace(output.String()) != dest {
			t.Fatalf("checkout text path = %q, want %q", output.String(), dest)
		}
		if got := runGit(dest, "config", "--local", "gitsi.devstackRepo"); got != "orders" {
			t.Fatalf("editable checkout repository marker = %q", got)
		}
	}
}
