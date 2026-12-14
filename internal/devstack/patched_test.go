package devstack

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// patchFixture builds a hub mirror with one commit on the mirrored branch and a clone standing for the edge's working copy.
func patchFixture(t *testing.T) (e Engine, clone, base string, git func(dir string, args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	git = func(dir string, args ...string) string {
		t.Helper()
		out, err := Exec(t.Context(), dir, nil, nil, append([]string{"git", "-c", "user.name=F", "-c", "user.email=f@example.invalid", "-c", "core.autocrlf=false"}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	clone = filepath.Join(t.TempDir(), "edge copy")
	if err := os.Mkdir(clone, 0o700); err != nil {
		t.Fatal(err)
	}
	git(clone, "init", "--quiet", "-b", "development")
	for name, body := range map[string]string{"a.txt": "one\ntwo\n", "crlf.txt": "x\r\ny\r\n", "bin.dat": "\x00\x01\x02"} {
		if err := os.WriteFile(filepath.Join(clone, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git(clone, "add", ".")
	git(clone, "commit", "-qm", "base")
	base = git(clone, "rev-parse", "HEAD")
	e = fixture(t)
	e.Run = Exec
	e.Bridge = t.TempDir()
	e.Manifest.Mode = "hub"
	e.Manifest.Repositories = map[string]Repository{"app": {Branch: "development"}}
	mirror := filepath.Join(e.Bridge, "app.git")
	git(e.Bridge, "init", "--quiet", "--bare", mirror)
	git(clone, "push", "--quiet", mirror, "HEAD:refs/gitsi/mirror/development")
	return e, clone, base, git
}

func TestPatchedTreeAppliesEdgeChanges(t *testing.T) {
	e, clone, base, git := patchFixture(t)
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(clone, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "one\nchanged\n")
	write("crlf.txt", "x\r\nz\r\n")
	write("bin.dat", "\x00\x09\x08\x07")
	write("new.txt", "brand new\n")
	git(clone, "add", "-N", "new.txt")
	patch := []byte(git(clone, "diff", "--binary", base) + "\n")

	dir, err := e.patchedTree(t.Context(), "pc@desk", "app", base, patch)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"a.txt": "one\nchanged\n", "crlf.txt": "x\r\nz\r\n", "bin.dat": "\x00\x09\x08\x07", "new.txt": "brand new\n"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", name, got, err, want)
		}
	}
	if head := git(dir, "rev-parse", "HEAD"); head != base || git(dir, "status", "--porcelain") == "" {
		t.Fatalf("the tree must sit on the base with the changes uncommitted: %s", head)
	}

	// preparing again replaces the previous tree
	if err := os.WriteFile(filepath.Join(dir, "stale.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir2, err := e.patchedTree(t.Context(), "pc@desk", "app", base, nil)
	if err != nil || dir2 != dir {
		t.Fatalf("second preparation: %v %v", dir2, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.txt")); !os.IsNotExist(err) || git(dir, "status", "--porcelain") != "" {
		t.Fatalf("an empty patch must give a clean tree at the base: %v", err)
	}
}

func TestPatchedTreeRefusals(t *testing.T) {
	e, clone, base, git := patchFixture(t)
	if err := os.WriteFile(filepath.Join(clone, "a.txt"), []byte("one\nedited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	patch := []byte(git(clone, "diff", "--binary") + "\n")
	// the mirror moves on: the patch no longer applies at the same line
	other := bytes.ReplaceAll(patch, []byte("-two"), []byte("-zzz"))
	if _, err := e.patchedTree(t.Context(), "pc@desk", "app", base, other); err == nil || !strings.Contains(err.Error(), "do not apply") {
		t.Fatalf("patch that does not apply: %v", err)
	}
	if _, err := e.patchedTree(t.Context(), "pc@desk", "app", strings.Repeat("a", 40), patch); err == nil || !strings.Contains(err.Error(), "not in the hub's mirror") {
		t.Fatalf("base missing: %v", err)
	}
	if _, err := e.patchedTree(t.Context(), "../x", "app", base, patch); err == nil {
		t.Fatal("an edge name that is a path must be refused")
	}
	if _, err := e.patchedTree(t.Context(), "pc@desk", "other", base, patch); err == nil {
		t.Fatal("a repository that is not mirrored must be refused")
	}
	if _, err := os.Stat(filepath.Join(e.Work, "patches", "pc@desk", "app")); !os.IsNotExist(err) {
		t.Fatalf("a failed preparation must leave no tree: %v", err)
	}
}

func TestPrunePatchesRemovesOnlyExpiredTreesAndEmptyEdges(t *testing.T) {
	root := filepath.Join(t.TempDir(), "patches")
	old := filepath.Join(root, "old-edge", "old-repo")
	fresh := filepath.Join(root, "fresh-edge", "fresh-repo")
	for _, dir := range []string{old, fresh, filepath.Join(root, "empty-edge")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldAt := time.Now().Add(-patchRetention - time.Hour)
	if err := os.Chtimes(old, oldAt, oldAt); err != nil {
		t.Fatal(err)
	}
	e := Engine{Work: filepath.Dir(root)}
	e.prunePatches()
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("expired tree still exists: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh tree was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "old-edge")); !os.IsNotExist(err) {
		t.Fatalf("empty old edge directory still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "empty-edge")); !os.IsNotExist(err) {
		t.Fatalf("empty edge directory still exists: %v", err)
	}
	Engine{Work: t.TempDir()}.prunePatches() // missing patch roots are harmless
}
