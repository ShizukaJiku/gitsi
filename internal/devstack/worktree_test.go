package devstack

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestApplyBuildsFromHubWorkingCopy(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "working copy")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := Exec(ctx, dir, nil, nil, append([]string{"git"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(dir, "init", "--quiet", "-b", "hub-edit")
	write(".gitignore", "ignored.txt\n")
	write("tracked.txt", "committed")
	write("deleted.txt", "to delete")
	git(dir, "add", ".")
	git(dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	git(dir, "remote", "add", "origin", "https://unreachable.invalid/app.git")
	commit := git(dir, "rev-parse", "HEAD")
	write("tracked.txt", "first edits")
	git(dir, "add", "tracked.txt")
	write("tracked.txt", "working one")
	write("untracked.txt", "new source")
	write("ignored.txt", "excluded")
	if err := os.Remove(filepath.Join(dir, "deleted.txt")); err != nil {
		t.Fatal(err)
	}
	before := git(dir, "status", "--porcelain=v1")

	e := fixture(t)
	e.Bridge = filepath.Join(t.TempDir(), "empty mirror directory")
	e.Worktrees = map[string]string{"app": dir}
	e.Manifest.Mode = "hub"
	e.Manifest.Repositories = map[string]Repository{"app": {Origin: "https://unreachable.invalid/app.git", Branch: "development"}}
	e.Manifest.Components["api"] = Component{Group: "sample", Service: "api", Image: "fixture/api", Repo: "app", Build: &Build{
		Command: []string{"fixture-build"},
	}}
	run := e.Run
	buildCount := 0
	expected := "working one"
	e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
		switch {
		case args[0] == "git":
			if slices.Contains(args, "ls-remote") || slices.Contains(args, "--git-dir") {
				t.Fatalf("the working copy build consulted a remote or bare mirror: %v", args)
			}
			if slices.Contains(args, "fetch") && !slices.Contains(args, filepath.ToSlash(e.Worktrees["app"])) {
				t.Fatalf("the snapshot did not fetch from the local path: %v", args)
			}
			return Exec(ctx, dir, env, in, args...)
		case args[0] == "fixture-build":
			buildCount++
			source := env["GITSI_DEVSTACK_REPO"]
			if !filepath.IsAbs(source) || source == e.Worktrees["app"] {
				t.Fatalf("build did not use an isolated snapshot: %s", source)
			}
			if env["GITSI_DEVSTACK_DIRTY"] != "true" || env["GITSI_DEVSTACK_BRANCH"] != "hub-edit" ||
				env["GITSI_DEVSTACK_COMMIT"] != commit || git(source, "rev-parse", "HEAD") != commit {
				t.Fatal("build metadata does not match the working copy")
			}
			for name, want := range map[string]string{"tracked.txt": expected, "untracked.txt": "new source"} {
				got, err := os.ReadFile(filepath.Join(source, name))
				if err != nil || string(got) != want {
					t.Fatalf("%s: %q, %v", name, got, err)
				}
			}
			for _, name := range []string{"deleted.txt", "ignored.txt"} {
				if _, err := os.Stat(filepath.Join(source, name)); !os.IsNotExist(err) {
					t.Fatalf("%s should not be in the build snapshot: %v", name, err)
				}
			}
			return nil, os.WriteFile(filepath.Join(source, "generated.txt"), []byte("build output"), 0o600)
		case slices.Contains(args, "image") && slices.Contains(args, "inspect"):
			return []byte(fmt.Sprintf("image-%d", buildCount)), nil
		default:
			return run(ctx, dir, env, in, args...)
		}
	}
	plan, err := e.Resolve(ctx, []string{"api"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.ResolveVersions(ctx, &plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(e.Work); !os.IsNotExist(err) {
		t.Fatalf("planning should leave the workspace untouched: %v", err)
	}
	if plan.Revisions["app"] != commit || !plan.Worktrees["app"].Dirty {
		t.Fatalf("plan did not report local sources: %#v", plan)
	}
	apply := func(want int) *Plan {
		t.Helper()
		state, err := e.Apply(ctx, []string{"api"}, false)
		if err != nil || buildCount != want {
			t.Fatalf("apply: builds=%d, want %d: %v", buildCount, want, err)
		}
		return state.Applied
	}
	first := apply(1)
	apply(1)
	if after := git(dir, "status", "--porcelain=v1"); before != after {
		t.Fatalf("build changed the editable repository:\n%s\n%s", before, after)
	}
	expected = "working two"
	write("tracked.txt", expected)
	if latest := apply(2); first.Worktrees["app"].Digest == latest.Worktrees["app"].Digest {
		t.Fatal("same-length working copy edit did not invalidate the previous build")
	}
}
