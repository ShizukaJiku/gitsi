package devstack

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSnapshotWorktreeRejectsChangesAndReportsGitFailures(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("requires Git")
	}
	ctx := t.Context()
	repo := filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) {
		t.Helper()
		if _, err := Exec(ctx, dir, nil, nil, append([]string{"git"}, args...)...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	runGit(repo, "init", "--quiet", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "source.txt"), []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(repo, "add", ".")
	runGit(repo, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")

	e := Engine{Run: Exec}
	expected, err := e.readWorktree(ctx, repo, "")
	if err != nil {
		t.Fatal(err)
	}

	changed := expected
	changed.Digest = strings.Repeat("0", len(changed.Digest))
	if err := e.snapshotWorktree(ctx, repo, filepath.Join(t.TempDir(), "changed"), changed); err == nil || !strings.Contains(err.Error(), "working copy changed during preparation") {
		t.Fatalf("changed working copy error = %v", err)
	}

	for _, stage := range []struct {
		name string
		arg  string
		want string
	}{
		{name: "init", arg: "init"},
		{name: "fetch", arg: "fetch", want: "could not copy HEAD"},
		{name: "verify fetched head", arg: "FETCH_HEAD^{commit}", want: "working copy HEAD changed"},
		{name: "set branch", arg: "symbolic-ref"},
		{name: "populate index", arg: "reset"},
	} {
		t.Run(stage.name, func(t *testing.T) {
			failed := false
			e.Run = func(ctx context.Context, dir string, env map[string]string, in io.Reader, args ...string) ([]byte, error) {
				if !failed && slices.Contains(args, stage.arg) {
					failed = true
					if stage.arg == "FETCH_HEAD^{commit}" {
						return []byte("different-commit"), nil
					}
					return nil, errors.New("synthetic git failure")
				}
				return Exec(ctx, dir, env, in, args...)
			}
			err := e.snapshotWorktree(ctx, repo, filepath.Join(t.TempDir(), "snapshot"), expected)
			if err == nil || !failed {
				t.Fatalf("snapshot error = %v; failure injected=%v", err, failed)
			}
			if stage.want != "" && !strings.Contains(err.Error(), stage.want) {
				t.Fatalf("snapshot error = %v, want %q", err, stage.want)
			}
		})
	}
}
