package remote

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

// Two edges send their folders to the same clone: each prepare gets its own snapshot, and none touches a clone in use.
func TestPrepareChecksOutTheCommitAskedFor(t *testing.T) {
	e, proj, work := repoRig(t, &runTr{out: ""})
	prepare := func(commit string) error {
		return e.CallHub(context.Background(), "run.prepare", prepareArgs{Name: "proy", Commit: commit}, nil, nil)
	}
	push := func(text string) string {
		write(t, filepath.Join(proj, "app.txt"), text)
		git(t, proj, "commit", "-qam", text)
		git(t, proj, "push", "-q", "--force", "hub", "HEAD:"+runRef)
		return git(t, proj, "rev-parse", "HEAD")
	}
	a := push("edge a")
	git(t, proj, "reset", "-q", "--hard", "HEAD~1")
	push("edge b")

	if err := prepare(a); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(work, "app.txt")); err != nil || string(b) != "edge a" {
		t.Fatalf("the clone holds what was asked for, not the last push: %q %v", b, err)
	}

	release, err := fsx.Lock(runLockPath(work), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := prepare(a); err == nil || !strings.Contains(err.Error(), "another run") {
		t.Fatalf("a clone in use is not touched: %v", err)
	}
}

// The wrapped line really runs in the hub's shell: it holds the lock while the command runs and refuses a folder that moved.
func TestClaimedCommandHoldsTheCloneAndRefusesAnotherSnapshot(t *testing.T) {
	gitIdentity(t)
	work := filepath.ToSlash(filepath.Join(t.TempDir(), "work"))
	git(t, filepath.Dir(work), "init", "-q", work)
	write(t, filepath.Join(work, "a"), "1")
	git(t, work, "add", ".")
	git(t, work, "commit", "-qm", "one")
	head := git(t, work, "rev-parse", "HEAD")

	run := func(commit string) (string, error) {
		var cmd *exec.Cmd
		if runtime.GOOS == "windows" {
			cmd = winps.Command(context.Background(), "-NoProfile", "-NonInteractive", "-Command", claimedCommand("windows", work, commit, "Write-Output ran"))
		} else {
			cmd = exec.Command("sh", "-c", claimedCommand("linux", work, commit, "echo ran"))
		}
		out, err := procx.Background(cmd).CombinedOutput()
		return string(out), err
	}
	if out, err := run(head); err != nil || !strings.Contains(out, "ran") {
		t.Fatalf("%v %s", err, out)
	}
	if out, err := run(strings.Repeat("0", 40)); err == nil || !strings.Contains(out, "replaced the folder") || strings.Contains(out, "ran\n") {
		t.Fatalf("another snapshot: %v %s", err, out)
	}
	release, err := fsx.Lock(runLockPath(work), 0)
	if errors.Is(err, fsx.ErrLocked) {
		t.Fatal("the lock outlived the shell")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if out, err := run(head); err == nil || !strings.Contains(out, "is using this working clone") {
		t.Fatalf("a clone in use: %v %s", err, out)
	}
}

// What -get brings is of the run that asked: another one's preparation refuses it, and a commit of the command itself does not.
func TestGetIsOfTheLastPreparation(t *testing.T) {
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, ".git", preparedFile), []byte("aaaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkPrepared(work, "aaaa"); err != nil {
		t.Error(err)
	}
	if err := checkPrepared(work, "bbbb"); err == nil {
		t.Error("the folder is of another run")
	}
}
