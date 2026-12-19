package devstack

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A repository may hold a submodule or a clone someone left inside it: neither is a file of the working copy.
func TestReadWorktreeWithNestedRepositories(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	git := func(dir string, args ...string) {
		t.Helper()
		args = append([]string{"git", "-c", "user.name=F", "-c", "user.email=f@example.invalid", "-c", "protocol.file.allow=always"}, args...)
		if _, err := Exec(ctx, dir, nil, nil, args...); err != nil {
			t.Fatal(args, err)
		}
	}
	commit := func(name string) string {
		dir := filepath.Join(root, name)
		git(root, "init", "-q", dir)
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		git(dir, "add", ".")
		git(dir, "commit", "-qm", name)
		return dir
	}
	lib, app := commit("lib"), commit("app")
	git(app, "clone", "-q", lib, "tools") // a clone left inside, untracked

	var warned []string
	e := Engine{Run: Exec, Progress: func(s string) { warned = append(warned, s) }}
	dest := filepath.Join(root, "copy")
	if _, err := e.readWorktree(ctx, app, dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dest, "tools")); !os.IsNotExist(err) || !strings.Contains(strings.Join(warned, "\n"), "tools") {
		t.Fatalf("the nested clone is left out, with a warning: %q %v", warned, err)
	}

	git(app, "submodule", "add", "-q", lib, "lib")
	git(app, "commit", "-qm", "sub")
	if _, err := e.readWorktree(ctx, app, ""); err == nil || !strings.Contains(err.Error(), "lib is a submodule") {
		t.Fatalf("%v", err)
	}
	// not checked out, as in a build from the mirror: nothing of it to read
	git(app, "submodule", "deinit", "-q", "--force", "lib")
	if _, err := e.readWorktree(ctx, app, ""); err != nil {
		t.Fatal(err)
	}
}
