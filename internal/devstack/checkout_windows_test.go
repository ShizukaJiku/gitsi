package devstack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHubCheckoutWritesLongGitPaths(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git for Windows")
	}
	ctx := t.Context()
	git := func(dir string, args ...string) string {
		t.Helper()
		raw, err := Exec(ctx, dir, nil, nil, gitCommand(args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(raw))
	}
	source, bridge := t.TempDir(), t.TempDir()
	repo, branch := "orders", "development"
	git(source, "init", "-q", "-b", branch)
	name := filepath.Join(strings.Repeat("source", 9), strings.Repeat("class", 9)+".java")
	raw := []byte("class Orders {}\n")
	if err := os.Mkdir(filepath.Join(source, filepath.Dir(name)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, ".gitattributes"), []byte("*.java text eol=lf\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(source, "add", ".")
	git(source, "-c", "user.name=Devstack fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	mirror := filepath.Join(bridge, repo+".git")
	git(bridge, "init", "-q", "--bare", mirror)
	git(source, "push", "--quiet", mirror, "HEAD:refs/gitsi/mirror/"+branch)
	commit := git(source, "rev-parse", "HEAD")

	work := t.TempDir()
	for len(work) < 150 {
		work = filepath.Join(work, strings.Repeat("nested", 4))
	}
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "core.longpaths")
	t.Setenv("GIT_CONFIG_VALUE_0", "false")
	t.Setenv("GIT_CONFIG_KEY_1", "fetch.unpackLimit")
	t.Setenv("GIT_CONFIG_VALUE_1", "1")
	e := Engine{Manifest: Manifest{Mode: "hub", Repositories: map[string]Repository{repo: {Branch: branch}}},
		Work: work, Bridge: bridge, Run: Exec}
	dir, err := e.checkout(ctx, repo, commit)
	if err != nil {
		t.Fatal(err)
	}
	editable, err := e.CheckoutEditable(ctx, repo, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, name), filepath.Join(editable.Path, name)} {
		if len(path) <= 260 {
			t.Fatalf("fixture does not exercise a long Windows path: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != string(raw) {
			t.Fatalf("checkout did not restore the source file: %q, %v", data, err)
		}
	}
}
