package devstack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckoutReusesMatchingCommitAndCleansDestination(t *testing.T) {
	ctx := t.Context()
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := Exec(ctx, dir, nil, nil, gitCommand(args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	source, work := t.TempDir(), t.TempDir()
	git(source, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(source, "tracked.txt"), []byte("tracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git(source, "add", "tracked.txt")
	git(source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	commit := git(source, "rev-parse", "HEAD")

	e := Engine{
		Manifest: Manifest{Repositories: map[string]Repository{"sample": {Branch: "main", Path: "."}}},
		Source:   source, Work: work, Run: Exec,
	}
	dest, err := e.checkout(ctx, "sample", commit)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "untracked.txt"), []byte("temporary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if reused, err := e.checkout(ctx, "sample", commit); err != nil || reused != dest {
		t.Fatalf("checkout reuse = %q, %v; want %q", reused, err, dest)
	}
	if _, err := os.Stat(filepath.Join(dest, "untracked.txt")); !os.IsNotExist(err) {
		t.Fatalf("checkout reuse left untracked file behind: %v", err)
	}

	// a git killed halfway (up cancelled) leaves its lock files: the next up must not trip over them for ever
	for _, unfinished := range []bool{false, true} {
		if unfinished {
			git(dest, "update-ref", "-d", "--no-deref", "HEAD")
		}
		for _, name := range []string{"index.lock", "HEAD.lock"} {
			if err := os.WriteFile(filepath.Join(dest, ".git", name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.checkout(ctx, "sample", commit); err != nil {
			t.Fatalf("checkout after an interrupted one (unfinished: %v): %v", unfinished, err)
		}
		if head := git(dest, "rev-parse", "HEAD"); head != commit {
			t.Fatalf("HEAD = %s, want %s", head, commit)
		}
	}
}
